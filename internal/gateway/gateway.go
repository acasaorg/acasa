// Package gateway is the only way to an app. It checks who may come in, keeps
// the session of acasa away from the app, and can close the door during an
// update. docs/architecture/apps.md explains the rules.
package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

// What Allow answers when somebody may not come in.
var (
	ErrSignedOut  = errors.New("nobody is signed in")
	ErrNotAllowed = errors.New("this person may not open the app")
)

const (
	checkEvery = time.Minute     // how long a connection may outlive the right to it
	endWithin  = 5 * time.Second // for connections that were cut off
)

// Options is what the gateway has to know about acasa.
type Options struct {
	// Allow says whether the sender of a request may open an app. It sees the
	// request as it came, and is asked again while a connection stays open.
	Allow func(r *http.Request, app string) error
	// SignIn is the address where a browser signs in before it may open an app.
	SignIn func(r *http.Request, app string) string
}

// Gateway knows every app and whether its door is open.
type Gateway struct {
	Options
	checkEvery time.Duration

	mu    sync.Mutex
	doors map[string]*door
}

// door belongs to one app. The lock of the gateway guards it.
type door struct {
	proxy   http.Handler
	idle    func() // closes the connections that nobody uses
	open    bool
	inside  map[*visit]struct{}
	emptied chan struct{} // closed when the last visitor has left, while somebody waits for it
}

type visit struct{ end context.CancelFunc }

// New returns a gateway without apps.
func New(o Options) *Gateway {
	return &Gateway{Options: o, checkEvery: checkEvery, doors: map[string]*door{}}
}

// Set says where an app listens. The door of a new app is closed, and that of a
// known one stays as it is.
func (g *Gateway) Set(app string, target netip.AddrPort) error {
	if app == "" || target.Port() == 0 || !target.Addr().IsLoopback() {
		return fmt.Errorf("the app %q can't be at %s: only this server itself may reach an app", app, target)
	}
	transport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		DisableCompression:  true, // the app and the browser agree on it
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     time.Minute,
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	d := g.doors[app]
	if d == nil {
		d = &door{inside: map[*visit]struct{}{}}
		g.doors[app] = d
	} else {
		d.idle()
	}
	d.proxy, d.idle = proxy(app, target, transport), transport.CloseIdleConnections
	return nil
}

// Open lets people in.
func (g *Gateway) Open(app string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	d := g.doors[app]
	if d == nil {
		return unknown(app)
	}
	d.open = true
	return nil
}

// Close lets nobody in any more. Who is inside can finish until ctx ends, and is
// cut off then. After an error the door is closed too, but a request may still
// be on its way to the app.
func (g *Gateway) Close(ctx context.Context, app string) error {
	g.mu.Lock()
	d := g.doors[app]
	if d == nil {
		g.mu.Unlock()
		return unknown(app)
	}
	d.open = false
	emptied := d.empty()
	g.mu.Unlock()

	select {
	case <-emptied:
		return nil
	case <-ctx.Done():
	}
	g.mu.Lock()
	for v := range d.inside {
		v.end()
	}
	g.mu.Unlock()
	select {
	case <-emptied:
		return nil
	case <-time.After(endWithin):
		return fmt.Errorf("some connections to the app %q didn't end", app)
	}
}

// Remove closes the door as Close does, and forgets the app.
func (g *Gateway) Remove(ctx context.Context, app string) error {
	err := g.Close(ctx, app)
	g.mu.Lock()
	defer g.mu.Unlock()
	if d := g.doors[app]; d != nil {
		d.idle()
		delete(g.doors, app)
	}
	return err
}

func unknown(app string) error { return fmt.Errorf("the gateway doesn't know the app %q", app) }

// empty returns a channel that is closed as soon as nobody is inside.
func (d *door) empty() <-chan struct{} {
	if d.emptied == nil {
		d.emptied = make(chan struct{})
	}
	emptied := d.emptied
	d.left()
	return emptied
}

// left tells those who wait that the last visitor is gone.
func (d *door) left() {
	if d.emptied != nil && len(d.inside) == 0 {
		close(d.emptied)
		d.emptied = nil
	}
}

// enter returns the way to the app, or false while the door is closed. The door
// and the list of visitors change together, so nobody slips in behind Close.
func (g *Gateway) enter(app string, end context.CancelFunc) (to http.Handler, leave func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	d := g.doors[app]
	if d == nil || !d.open {
		return nil, nil, false
	}
	v := &visit{end}
	d.inside[v] = struct{}{}
	return d.proxy, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		delete(d.inside, v)
		d.left()
	}, true
}

// Handler answers on the port of one app. Each app has a port of its own and
// never shares an address with acasa, because a script in a page may do
// everything that the visitor may do on the same address.
func (g *Gateway) Handler(app string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := g.Allow(r, app); err != nil {
			g.refuse(w, r, app, err)
			return
		}
		ctx, end := context.WithCancel(r.Context())
		defer end()
		to, leave, ok := g.enter(app, end)
		if !ok {
			answer(w, http.StatusServiceUnavailable, "app_closed")
			return
		}
		defer leave()
		// Somebody who doesn't read any more must not hold up Close.
		defer context.AfterFunc(ctx, func() { _ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Second)) })()
		defer g.watch(ctx, r, app, end)()
		to.ServeHTTP(finalOnly{w}, r.WithContext(ctx))
	})
}

// watch ends a long connection when its sender may not open the app any more.
func (g *Gateway) watch(ctx context.Context, r *http.Request, app string, end context.CancelFunc) (stop func()) {
	first := time.AfterFunc(g.checkEvery, func() {
		tick := time.NewTicker(g.checkEvery)
		defer tick.Stop()
		for g.Allow(r, app) == nil {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
		end()
	})
	return func() { first.Stop() }
}

func (g *Gateway) refuse(w http.ResponseWriter, r *http.Request, app string, err error) {
	switch {
	case errors.Is(err, ErrNotAllowed):
		answer(w, http.StatusForbidden, "app_not_allowed")
	case !errors.Is(err, ErrSignedOut):
		slog.Error("checking who opens an app", "app", app, "error", err)
		answer(w, http.StatusInternalServerError, "internal")
	case opensPage(r):
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, g.SignIn(r, app), http.StatusSeeOther)
	default:
		answer(w, http.StatusUnauthorized, "signed_out")
	}
}

// opensPage says whether a person sees the answer, and not a script or a program.
func opensPage(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" {
		return mode == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document"
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html") // over plain HTTP, browsers leave out the others
}

func answer(w http.ResponseWriter, status int, code string) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	if status == http.StatusServiceUnavailable {
		h.Set("Retry-After", "5")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code})
}

func proxy(app string, target netip.AddrPort, transport http.RoundTripper) http.Handler {
	to := &url.URL{Scheme: "http", Host: target.String()}
	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(to)
			r.Out.Host = r.In.Host                 // apps compare it with Origin
			r.Out.URL.RawQuery = r.In.URL.RawQuery // as it was sent, also when Go can't read it
			cleanRequest(r.Out.Header)
			r.SetXForwarded()
		},
		ModifyResponse: func(res *http.Response) error {
			cleanAnswer(res.Header)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				answer(w, http.StatusServiceUnavailable, "app_closed")
				return
			}
			slog.Warn("an app doesn't answer", "app", app, "error", err)
			answer(w, http.StatusBadGateway, "app_unreachable")
		},
	}
}

// finalOnly holds back answers such as 103 Early Hints, which come before the
// real one and go past cleanAnswer.
type finalOnly struct{ http.ResponseWriter }

func (w finalOnly) WriteHeader(status int) {
	if status >= 200 || status == http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(status)
	}
}

// Unwrap lets the proxy flush, and take over the connection for a WebSocket.
func (w finalOnly) Unwrap() http.ResponseWriter { return w.ResponseWriter }
