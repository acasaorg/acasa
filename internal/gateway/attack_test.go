package gateway

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ended is a context that is over, so Close cuts everybody off at once.
func ended(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

func dial(t *testing.T, front *httptest.Server, text string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", front.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.WriteString(conn, text); err != nil {
		t.Fatal(err)
	}
	return conn, bufio.NewReader(conn)
}

func read(t *testing.T, in *bufio.Reader) (status int, body string) {
	t.Helper()
	res, err := http.ReadResponse(in, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(raw)
}

// Apps trust the gateway, so they would believe each of these.
func TestNobodyWritesWhoTheyAre(t *testing.T) {
	var got http.Header
	_, front := opened(t, everybody, func(_ http.ResponseWriter, r *http.Request) { got = r.Header })
	forged := http.Header{"Authorization": {"Basic YTpi", "Bearer acasa_forged"}, "X-App": {"yes"}, "Accept-Language": {"ro"}}
	for _, name := range []string{
		"X-Forwarded-User", "X-Forwarded-Email", "X-Forwarded-Groups", "X-Forwarded-Port", "X-Forwarded-Prefix",
		"X-Forwarded-Server", "Remote-User", "Remote-Email", "X-Remote-User", "X-Auth-Request-User", "X-Webauth-User",
		"X-Authentik-Username", "Tailscale-User-Login", "Cf-Access-Authenticated-User-Email", "X-Original-Forwarded-For",
		"X-Original-Host", "X-Cluster-Client-Ip", "Client-Ip", "X-Host", "X-Scheme", "Front-End-Https", "Proxy",
		"X.Forwarded.For", "X-Forwarded", "X-Auth-User", "X-Auth-Email", "X-User", "X-Email", "X-Groups", "User", "Http-Remote-User",
		"X-Authenticated-User", "X-Authelia-User", "X-Goog-Authenticated-User-Email", "X-Goog-Iap-Jwt-Assertion", "X-Ms-Client-Principal",
		"X-Ms-Client-Principal-Name", "X-Ms-Token-Aad-Id-Token", "X-Amzn-Oidc-Identity", "X-Pomerium-Claim-Email", "X-Vouch-User",
		"X-Token-Subject", "X-Token-User-Email", "X-Ssl-Client-Cn", "Ssl-Client-Cert", "X-Client-Cert", "Client-Cert", "X-Proxyuser-Ip",
		"Oidc-Claim-Email", "X-Consumer-Username", "X-Jwt-Assertion",
	} {
		forged[name] = []string{"forged"}
	}
	// These belong to apps, although they look alike.
	own := []string{
		"X-Auth-Token", "X-User-Id", "X-Token", "X-Api-Key", "X-Emby-Authorization", "X-Csrf-Token", "X-Requested-With", "X-Client-Version",
		"X-Amz-Date", "X-Amzn-Trace-Id", "X-Ms-Version", "User-Agent", "Destination", "Ocs-Apirequest",
	}
	for _, name := range own {
		forged[name] = []string{"own"}
	}
	send(t, front, "GET", "/", forged)
	for name, values := range got {
		if strings.Contains(fmt.Sprint(values), "forged") {
			t.Errorf("the app believes %s: %s", name, values)
		}
	}
	for _, name := range own {
		if got.Get(name) != "own" {
			t.Errorf("the app misses %s", name)
		}
	}
	if got.Get("X-App") != "yes" || got.Get("Accept-Language") != "ro" || got.Get("Authorization") != "Basic YTpi" {
		t.Errorf("something of the app is missing: %v", got)
	}
}

// Behind another protocol, a visitor could send the app any header again.
func TestOnlyWebSocketsLeaveHTTP(t *testing.T) {
	_, front := opened(t, everybody, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "upgrade=%q settings=%q", r.Header.Get("Upgrade"), r.Header.Get("Http2-Settings"))
	})
	_, in := dial(t, front, "GET / HTTP/1.1\r\nHost: x\r\nConnection: Upgrade, HTTP2-Settings\r\nUpgrade: h2c\r\nHTTP2-Settings: AAMAAABkAAQAAP__\r\n\r\n")
	if status, body := read(t, in); status != 200 || body != `upgrade="" settings=""` {
		t.Error(status, body)
	}
}

func TestTheAddressOfTheVisitor(t *testing.T) {
	var got string
	g, _ := opened(t, everybody, func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Get("X-Forwarded-For") })
	for from, want := range map[string]string{
		"192.168.1.5:99": "192.168.1.5", "[::ffff:192.168.1.5]:99": "192.168.1.5", "[fe80::1%eth0]:99": "fe80::1", "[fd00::1]:99": "fd00::1",
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		r.RemoteAddr = from
		g.Handler("photos").ServeHTTP(httptest.NewRecorder(), r)
		if got != want {
			t.Errorf("%s: the app got %q, want %q", from, got, want)
		}
	}
}

// An upload that stops in the middle can't keep an update waiting.
func TestClosingOnAnUploadThatStopped(t *testing.T) {
	inside := make(chan struct{})
	g, front := opened(t, everybody, func(_ http.ResponseWriter, r *http.Request) {
		close(inside)
		_, _ = io.Copy(io.Discard, r.Body)
	})
	dial(t, front, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\nstart")
	<-inside
	if err := g.Close(ended(t), "photos"); err != nil {
		t.Error(err)
	}
}

func TestClosingOnAWebSocketThatDoesNotRead(t *testing.T) {
	g, front := opened(t, everybody, func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		for part := make([]byte, 1<<20); ; {
			if _, err := conn.Write(part); err != nil {
				return
			}
		}
	})
	_, in := dial(t, front, "GET / HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	if _, err := in.ReadByte(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // until everything between them is full
	if err := g.Close(ended(t), "photos"); err != nil {
		t.Error(err)
	}
}

// The browser uses its connection again after it was told that the app is closed.
func TestAfterBeingCutOff(t *testing.T) {
	inside := make(chan struct{}, 1)
	g, front := opened(t, everybody, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			inside <- struct{}{}
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, "fine")
	})
	conn, in := dial(t, front, "GET /slow HTTP/1.1\r\nHost: x\r\n\r\n")
	<-inside
	if err := g.Close(ended(t), "photos"); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(in, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != 503 || !strings.Contains(string(body), "app_closed") {
		t.Error(res.StatusCode, string(body))
	}
	if res.Close {
		return // the browser opens a new one
	}
	if err := g.Open("photos"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
	if status, body := read(t, in); status != 200 || body != "fine" {
		t.Error(status, body)
	}
}

// Whoever loses the right while the app still thinks is told so, and not that
// the app is closed.
func TestLosingTheRightWhileWaiting(t *testing.T) {
	var out atomic.Bool
	g, front := opened(t, func(*http.Request) error {
		if out.Load() {
			return ErrNotAllowed
		}
		return nil
	}, func(_ http.ResponseWriter, r *http.Request) {
		out.Store(true)
		<-r.Context().Done()
	})
	g.checkEvery = 20 * time.Millisecond
	if res, body := send(t, front, "GET", "/", nil); res.StatusCode != 403 || !strings.Contains(body, "app_not_allowed") {
		t.Error(res.StatusCode, body)
	}
}

func TestAnAppThatHangs(t *testing.T) {
	g, front := opened(t, everybody, nil)
	stop := make(chan struct{})
	behind := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stop }))
	defer behind.Close()
	defer close(stop)
	g.answerWithin = 50 * time.Millisecond
	if err := g.Set("photos", netip.MustParseAddrPort(behind.Listener.Addr().String())); err != nil {
		t.Fatal(err)
	}
	if res, body := send(t, front, "GET", "/", nil); res.StatusCode != 504 || !strings.Contains(body, "app_too_slow") {
		t.Error(res.StatusCode, body)
	}
}

// An update must not go on behind a door that somebody opened again.
func TestOpenedAgainWhileClosing(t *testing.T) {
	inside, finish := make(chan struct{}), make(chan struct{})
	g, front := opened(t, everybody, func(http.ResponseWriter, *http.Request) {
		close(inside)
		<-finish
	})
	dial(t, front, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
	<-inside
	closed := make(chan error)
	go func() { closed <- g.Close(t.Context(), "photos") }()
	time.Sleep(50 * time.Millisecond)
	if err := g.Open("photos"); err != nil {
		t.Fatal(err)
	}
	close(finish)
	if err := <-closed; err == nil {
		t.Error("Close says that the app is quiet, but its door is open")
	}
}

// The next version of the app must not get a request on a connection to the old one.
func TestClosingEndsTheConnectionsToTheApp(t *testing.T) {
	var connections atomic.Int32
	behind := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	behind.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			connections.Add(1)
		case http.StateClosed:
			connections.Add(-1)
		}
	}
	behind.Start()
	defer behind.Close()
	g, front := opened(t, everybody, nil)
	if err := errors.Join(g.Set("photos", netip.MustParseAddrPort(behind.Listener.Addr().String()))); err != nil {
		t.Fatal(err)
	}
	send(t, front, "GET", "/", nil)
	if err := g.Close(t.Context(), "photos"); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		if connections.Load() == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("%d connections are still open", connections.Load())
}

// An admin takes the app away while somebody comes in: they had the right when
// the gateway asked, but aren't in the list of those inside yet.
func TestTakingAnAppAwayFromSomebodyWhoIsComingIn(t *testing.T) {
	for name, end := range map[string]func(*Gateway) error{
		"recheck": func(g *Gateway) error { g.Recheck("photos"); return nil },
		"a new app with the same name": func(g *Gateway) error {
			return errors.Join(g.Remove(t.Context(), "photos"), g.Set("photos", netip.MustParseAddrPort("127.0.0.1:9")), g.Open("photos"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			var g *Gateway
			var asked atomic.Int32
			g, front := opened(t, func(*http.Request) error {
				if asked.Add(1) > 1 {
					return ErrNotAllowed
				}
				return end(g)
			}, hello)
			if res, body := send(t, front, "GET", "/", nil); res.StatusCode != 403 || !strings.Contains(body, "app_not_allowed") {
				t.Error(res.StatusCode, body)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := g.Close(ctx, "photos"); err != nil {
				t.Error("somebody is still inside:", err)
			}
		})
	}
}

// The second question can hang, for example at a remote access provider.
func TestClosingWhileTheSecondQuestionHangs(t *testing.T) {
	var g *Gateway
	var asked atomic.Int32
	hangs := make(chan struct{})
	g, front := opened(t, func(r *http.Request) error {
		if asked.Add(1) == 1 {
			g.Recheck("photos")
			return nil
		}
		close(hangs)
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
		return errors.New("no answer")
	}, hello)
	done := make(chan struct{})
	go func() { defer close(done); send(t, front, "GET", "/", nil) }()
	<-hangs
	if err := g.Close(ended(t), "photos"); err != nil {
		t.Error(err)
	}
	<-done
}
