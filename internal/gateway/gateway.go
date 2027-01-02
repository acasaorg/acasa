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

	"github.com/acasaorg/acasa/internal/accounts"
)

// What Allow answers when somebody may not come in.
var (
	ErrSignedOut  = errors.New("nobody is signed in")
	ErrNotAllowed = errors.New("this person may not open the app")
)

// errClosed ends the visits that are still going on when the door closes.
var errClosed = errors.New("the door of the app is closed")

const (
	checkEvery   = time.Minute      // how long a connection may outlive the right to it
	endWithin    = 5 * time.Second  // for connections that were cut off
	answerWithin = 10 * time.Minute // for an app to begin its answer, after it has the whole request
)

// Options is what the gateway has to know about acasa.
type Options struct {
	// Allow says whether the sender of a request may open an app. It sees the
	// request as it came, and is asked again while a connection stays open.
	Allow func(r *http.Request, app string) error
	// Authenticate is like Allow, and also returns the authenticated account ID
	// used for per-account cookie sealing and browser storage clearing. When set,
	// it takes precedence over Allow.
	Authenticate func(r *http.Request, app string) (accountID string, err error)
	// SignIn is the address where a browser signs in before it may open an app,
	// or empty when nobody can tell.
	SignIn func(r *http.Request, app string) string
	// AllowedHosts returns the hostnames/addresses allowed for app on request r,
	// along with the app's own listening port (0 if default). When nil, Host
	// filtering is skipped.
	AllowedHosts func(r *http.Request, app string) (hosts []string, appPort uint16)
	// Sealer encrypts HttpOnly and listed app cookies per (app, account) and
	// seals the per-app last-account marker cookie.
	Sealer *Sealer
	// RequireAccountMarker requires a valid last-account marker cookie even on
	// non-browser requests before proxying.
	RequireAccountMarker bool
}

// Gateway knows every app and whether its door is open.
type Gateway struct {
	Options
	checkEvery, answerWithin time.Duration // shorter in a test

	mu       sync.Mutex
	doors    map[string]*door
	policies map[string]AppPolicy
	learned  map[string]map[string]bool // app -> cookie names observed with HttpOnly
	changes  uint64                     // how often somebody lost the right to an app
}

// door belongs to one app. The lock of the gateway guards it.
type door struct {
	proxy   http.Handler
	idle    func() // closes the connections that nobody uses
	open    bool
	inside  map[*visit]struct{}
	emptied chan struct{} // closed when the last visitor has left, while somebody waits for it
}

type visit struct {
	end   context.CancelCauseFunc
	again func() // asks once more whether the visitor may be here
}

// New returns a gateway without apps.
func New(o Options) *Gateway {
	return &Gateway{
		Options:      o,
		checkEvery:   checkEvery,
		answerWithin: answerWithin,
		doors:        map[string]*door{},
		policies:     map[string]AppPolicy{},
		learned:      map[string]map[string]bool{},
	}
}

// SetPolicy configures per-app cookie sealing and allowed cross-origin rules.
func (g *Gateway) SetPolicy(app string, policy AppPolicy) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.policies[app] = policy
}

// SetSealer replaces the gateway's cookie sealer.
func (g *Gateway) SetSealer(sealer *Sealer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.Sealer = sealer
}

func (g *Gateway) sealer() *Sealer {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.Sealer
}

func (g *Gateway) policyOf(app string) AppPolicy {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.policies[app]
}

func (g *Gateway) learnHTTPOnly(app, name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	m := g.learned[app]
	if m == nil {
		m = map[string]bool{}
		g.learned[app] = m
	}
	m[name] = true
}

func (g *Gateway) isLearnedHTTPOnly(app, name string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.learned[app][name]
}

func (g *Gateway) checkAccess(r *http.Request, app string) (string, error) {
	if g.Authenticate != nil {
		return g.Authenticate(r, app)
	}
	if g.Allow != nil {
		return "", g.Allow(r, app)
	}
	return "", nil
}

type reqMetaKey struct{}

type reqMeta struct {
	accountID  string
	needMarker bool
	secure     bool
}

func reachable(app string, target netip.AddrPort) error {
	if app == "" || target.Port() == 0 || !target.Addr().IsLoopback() {
		return fmt.Errorf("the app %q can't be at %s: only this server itself may reach an app", app, target)
	}
	return nil
}

// Set says where an app listens. The door of a new app is closed, and that of a
// known one stays as it is.
func (g *Gateway) Set(app string, target netip.AddrPort) error {
	if err := reachable(app, target); err != nil {
		return err
	}
	transport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		DisableCompression:    true, // the app and the browser agree on it
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       time.Minute,
		ResponseHeaderTimeout: g.answerWithin,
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
	d.proxy, d.idle = g.proxy(app, target, transport), transport.CloseIdleConnections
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
		return g.quiet(d, app)
	case <-ctx.Done():
	}
	g.mu.Lock()
	for v := range d.inside {
		v.end(errClosed)
	}
	g.mu.Unlock()
	select {
	case <-emptied:
		return g.quiet(d, app)
	case <-time.After(endWithin):
		return fmt.Errorf("some connections to the app %q didn't end", app)
	}
}

// quiet ends the unused connections to the app, so that its next version gets
// new ones. It fails when somebody opened the door again in the meantime.
func (g *Gateway) quiet(d *door, app string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if d.open {
		return fmt.Errorf("the door of the app %q was opened again while it closed", app)
	}
	d.idle()
	return nil
}

// Recheck asks at once whether everybody inside may still be there, and not
// only after a minute. Call it after taking away the right to an app.
func (g *Gateway) Recheck(app string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.changes++ // for those who were allowed in, but aren't inside yet
	if d := g.doors[app]; d != nil {
		for v := range d.inside {
			go v.again()
		}
	}
}

// RecheckAll is Recheck for every app, after somebody lost a session.
func (g *Gateway) RecheckAll() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.changes++
	for _, d := range g.doors {
		for v := range d.inside {
			go v.again()
		}
	}
}

// Remove closes the door as Close does, and forgets the app.
func (g *Gateway) Remove(ctx context.Context, app string) error {
	err := g.Close(ctx, app)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.changes++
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

func (g *Gateway) changed() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.changes
}

// enter returns the way to the app, or false while the door is closed. The door
// and the list of visitors change together, so nobody slips in behind Close.
func (g *Gateway) enter(app string, v *visit) (to http.Handler, leave func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	d := g.doors[app]
	if d == nil || !d.open {
		return nil, nil, false
	}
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
		if g.AllowedHosts != nil {
			hosts, appPort := g.AllowedHosts(r, app)
			if hosts != nil && !isAllowedHost(r.Host, r.TLS != nil, appPort, hosts) {
				refuseUnknownHost(w, r)
				return
			}
		}
		policy := g.policyOf(app)
		if !checkOrigin(r, policy.AllowedOrigins) {
			answer(w, http.StatusForbidden, "forbidden_origin")
			return
		}
		before := g.changed()
		accountID, err := g.checkAccess(r, app)
		if err != nil {
			g.refuse(w, r, app, err)
			return
		}
		sealer := g.sealer()
		var needMarker bool
		if sealer != nil && accountID != "" {
			matched, present := checkAccountMarker(r, app, accountID, sealer)
			if !matched {
				if present || g.RequireAccountMarker || isBrowserContext(r) {
					serveAccountSwitch(w, r, app, accountID, sealer)
					return
				}
				needMarker = true
			}
		}
		ctx, end := context.WithCancelCause(r.Context())
		defer end(nil)
		ctx = context.WithValue(ctx, reqMetaKey{}, reqMeta{
			accountID:  accountID,
			needMarker: needMarker,
			secure:     r.TLS != nil,
		})
		again := func() {
			if _, err := g.checkAccess(r.WithContext(ctx), app); err != nil {
				end(err)
			}
		}
		to, leave, ok := g.enter(app, &visit{end, again})
		if !ok {
			answer(w, http.StatusServiceUnavailable, "app_closed")
			return
		}
		defer leave()
		// Whoever lost the right between the question and here wasn't in the list
		// that Recheck goes through.
		if g.changed() != before {
			if _, err := g.checkAccess(r.WithContext(ctx), app); err != nil {
				g.refuse(w, r, app, err)
				return
			}
		}
		// Somebody who stops reading, or stops in the middle of an upload, must not
		// hold up Close.
		defer context.AfterFunc(ctx, func() {
			c := http.NewResponseController(w)
			_ = c.SetReadDeadline(time.Now())
			_ = c.SetWriteDeadline(time.Now().Add(time.Second))
		})()
		defer g.watch(ctx, again)()
		to.ServeHTTP(finalOnly{w}, r.WithContext(ctx))
	})
}

// watch asks again and again during a long connection.
func (g *Gateway) watch(ctx context.Context, again func()) (stop func()) {
	first := time.AfterFunc(g.checkEvery, func() {
		tick := time.NewTicker(g.checkEvery)
		defer tick.Stop()
		for ctx.Err() == nil {
			again()
			select {
			case <-ctx.Done():
			case <-tick.C:
			}
		}
	})
	return func() { first.Stop() }
}

func (g *Gateway) refuse(w http.ResponseWriter, r *http.Request, app string, err error) {
	if errors.Is(err, accounts.ErrTwoPeople) {
		accounts.ForgetAdded(w.Header(), r)
		err = ErrSignedOut
	}
	switch {
	case errors.Is(err, ErrNotAllowed):
		answer(w, http.StatusForbidden, "app_not_allowed")
	case r.Context().Err() != nil: // the visitor went away, and nobody reads this
		answer(w, http.StatusServiceUnavailable, "canceled")
	case !errors.Is(err, ErrSignedOut):
		slog.Error("checking who opens an app", "app", app, "error", err)
		answer(w, http.StatusInternalServerError, "internal_error")
	default:
		if opensPage(r) {
			if to := g.SignIn(r, app); to != "" {
				w.Header().Set("Cache-Control", "no-store")
				http.Redirect(w, r, to, http.StatusSeeOther)
				return
			}
		}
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

func (g *Gateway) proxy(app string, target netip.AddrPort, transport http.RoundTripper) http.Handler {
	to := &url.URL{Scheme: "http", Host: target.String()}
	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(to)
			r.Out.Host = r.In.Host                 // apps compare it with Origin
			r.Out.URL.RawQuery = r.In.URL.RawQuery // as it was sent, also when Go can't read it
			cleanRequest(r.Out.Header)
			meta, _ := r.In.Context().Value(reqMetaKey{}).(reqMeta)
			unsealRequestCookies(
				app, meta.accountID, g.policyOf(app),
				func(name string) bool { return g.isLearnedHTTPOnly(app, name) },
				r.Out.Header, g.sealer(),
			)
			r.SetXForwarded()
			if from, err := netip.ParseAddrPort(r.In.RemoteAddr); err == nil {
				// As every app can read it: without the name of our network card.
				r.Out.Header.Set("X-Forwarded-For", from.Addr().Unmap().WithZone("").String())
			}
		},
		ModifyResponse: func(res *http.Response) error {
			cleanAnswer(res.Header)
			meta, _ := res.Request.Context().Value(reqMetaKey{}).(reqMeta)
			sealer := g.sealer()
			sealResponseCookies(
				app, meta.accountID, g.policyOf(app),
				func(name string) bool { return g.isLearnedHTTPOnly(app, name) },
				func(name string) { g.learnHTTPOnly(app, name) },
				res.Header, sealer,
			)
			if meta.needMarker {
				stampAccountMarker(res.Header, app, meta.accountID, meta.secure, sealer)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				w.Header().Set("Connection", "close") // a part of the request may be missing
				if cause := context.Cause(r.Context()); errors.Is(cause, ErrSignedOut) || errors.Is(cause, ErrNotAllowed) {
					g.refuse(w, r.WithContext(context.WithoutCancel(r.Context())), app, cause)
					return
				}
				answer(w, http.StatusServiceUnavailable, "app_closed")
				return
			}
			slog.Warn("an app doesn't answer", "app", app, "error", err)
			var dial *net.OpError
			var slow net.Error
			if !errors.As(err, &dial) && errors.As(err, &slow) && slow.Timeout() {
				answer(w, http.StatusGatewayTimeout, "app_too_slow")
				return
			}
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
