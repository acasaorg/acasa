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

// opened starts an app and a gateway in front of it, with an open door.
func opened(t *testing.T, allow func(*http.Request) error, app http.HandlerFunc) (*Gateway, *httptest.Server) {
	t.Helper()
	behind := httptest.NewServer(app)
	t.Cleanup(behind.Close)
	g := New(Options{
		Allow:  func(r *http.Request, _ string) error { return allow(r) },
		SignIn: func(_ *http.Request, app string) string { return "http://acasa.test/?app=" + app },
	})
	if err := errors.Join(g.Set("photos", netip.MustParseAddrPort(behind.Listener.Addr().String())), g.Open("photos")); err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(g.Handler("photos"))
	t.Cleanup(front.Close)
	return g, front
}

func everybody(*http.Request) error { return nil }

type answered struct {
	StatusCode int
	Header     http.Header
}

func send(t *testing.T, front *httptest.Server, method, path string, header http.Header) (answered, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, front.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if header != nil {
		req.Header = header
	}
	res, err := http.DefaultTransport.RoundTrip(req) // follows no redirect
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answered{res.StatusCode, res.Header}, string(body)
}

func TestAnAppNeverSeesTheSession(t *testing.T) {
	var got *http.Request
	_, front := opened(t, func(r *http.Request) error {
		if r.Header.Get("X-Acasa-Peer-Ref") != "p" {
			t.Error("Allow doesn't see the request as it came")
		}
		return nil
	}, func(_ http.ResponseWriter, r *http.Request) { got = r })
	send(t, front, "GET", "/a%2Fb//c?x=1;y=%zz", http.Header{
		"Cookie":            {"a=1; acasa_session=secret; b=2", "__Host-acasa_session=secret;c=\"3\"; acasa_session =secret"},
		"Authorization":     {"bearer  acasa_secret"},
		"X-Acasa-Peer-Ref":  {"p"},
		"X-Forwarded-For":   {"6.6.6.6"},
		"X_forwarded_for":   {"6.6.6.6"},
		"X-Forwarded-Proto": {"https"},
		"Forwarded":         {"for=6.6.6.6"},
		"X-Real-Ip":         {"6.6.6.6"},
	})
	if want := "a=1; b=2; c=\"3\""; got.Header.Get("Cookie") != want || len(got.Header["Cookie"]) != 1 {
		t.Errorf("cookies %q", got.Header["Cookie"])
	}
	all := fmt.Sprint(got.Header)
	if strings.Contains(all, "secret") || strings.Contains(all, "6.6.6.6") || strings.Contains(all, "Acasa") {
		t.Errorf("the app got %s", all)
	}
	if got.Header.Get("X-Forwarded-For") != "127.0.0.1" || got.Header.Get("X-Forwarded-Proto") != "http" {
		t.Errorf("the app doesn't know who asks: %s", all)
	}
	if got.Host != strings.TrimPrefix(front.URL, "http://") || got.RequestURI != "/a%2Fb//c?x=1;y=%zz" {
		t.Errorf("changed to %s%s", got.Host, got.RequestURI)
	}
	send(t, front, "GET", "/", http.Header{"X-Acasa-Peer-Ref": {"p"}, "Authorization": {"Bearer of-the-app"}})
	if got.Header.Get("Authorization") != "Bearer of-the-app" {
		t.Error("the app lost its own token")
	}
}

func TestAnAppChangesOnlyItself(t *testing.T) {
	_, front := opened(t, everybody, func(w http.ResponseWriter, _ *http.Request) {
		h := w.Header()
		h.Set("Link", "</a.css>")
		h.Set("Set-Cookie", "acasa_session=early")
		w.WriteHeader(http.StatusEarlyHints)
		h["Set-Cookie"] = []string{"a=1; Path=/", "acasa_session=evil; Path=/", " ACASA_session =evil", "=acasa_session=evil", "acasa_session", "__Host-acasa_session=evil", "acasa_sessions=2"}
		h.Set("Clear-Site-Data", `"cookies"`)
		h.Set("Strict-Transport-Security", "max-age=99999999")
		h.Set("Alt-Svc", `h3=":1"`)
		h.Set("X-Acasa-Peer-Ref", "p")
		h.Set("X-App", "yes")
	})
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", strings.TrimPrefix(front.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.HasPrefix(text, "HTTP/1.1 200") || strings.Count(text, "Set-Cookie: ") != 2 ||
		!strings.Contains(text, "a=1") || !strings.Contains(text, "acasa_sessions=2") || !strings.Contains(text, "X-App: yes") {
		t.Error(text)
	}
	for _, bad := range []string{"evil", "early", "Clear-Site", "Strict", "Alt-Svc", "X-Acasa"} {
		if strings.Contains(text, bad) {
			t.Errorf("%s got through:\n%s", bad, text)
		}
	}
}

func TestWhoComesIn(t *testing.T) {
	var says error
	visits := 0
	g, front := opened(t, func(*http.Request) error { return says }, func(http.ResponseWriter, *http.Request) { visits++ })
	page := http.Header{"Accept": {"text/html,*/*"}}
	for _, c := range []struct {
		says   error
		method string
		header http.Header
		status int
		body   string
	}{
		{ErrSignedOut, "GET", page, 303, ""},
		{ErrSignedOut, "GET", http.Header{"Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"document"}}, 303, ""},
		{ErrSignedOut, "GET", http.Header{"Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"iframe"}, "Accept": {"text/html"}}, 401, `{"code":"signed_out"}`},
		{ErrSignedOut, "GET", nil, 401, `{"code":"signed_out"}`},
		{ErrSignedOut, "POST", page, 401, `{"code":"signed_out"}`},
		{fmt.Errorf("a member: %w", ErrNotAllowed), "GET", page, 403, `{"code":"app_not_allowed"}`},
		{errors.New("the database is gone"), "GET", page, 500, `{"code":"internal_error"}`},
		{nil, "GET", page, 200, ""},
	} {
		says = c.says
		res, body := send(t, front, c.method, "/", c.header)
		if res.StatusCode != c.status || c.status != 303 && strings.TrimSpace(body) != c.body {
			t.Errorf("%v, %s %v: %d %s", c.says, c.method, c.header, res.StatusCode, body)
		}
		if to := res.Header.Get("Location"); c.status == 303 && to != "http://acasa.test/?app=photos" {
			t.Errorf("sent to %s", to)
		}
	}
	if visits != 1 {
		t.Errorf("the app had %d visits, want 1", visits)
	}
	if err := g.Remove(t.Context(), "photos"); err != nil {
		t.Fatal(err)
	}
	if res, body := send(t, front, "GET", "/", nil); res.StatusCode != 503 || !strings.Contains(body, "app_closed") || visits != 1 {
		t.Error(res.StatusCode, body)
	}
}

func TestOnlyThisServerReachesAnApp(t *testing.T) {
	g := New(Options{})
	for _, target := range []string{"192.168.1.2:80", "0.0.0.0:80", "127.0.0.1:0", "[fe80::1]:80"} {
		if g.Set("photos", netip.MustParseAddrPort(target)) == nil {
			t.Errorf("%s is allowed", target)
		}
	}
	if err := g.Set("photos", netip.MustParseAddrPort("[::1]:80")); err != nil {
		t.Error(err)
	}
	if g.Open("other") == nil || g.Close(t.Context(), "other") == nil {
		t.Error("an unknown app has a door")
	}
}

// websocket opens one through the gateway and says hello.
func websocket(t *testing.T, front *httptest.Server) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", strings.TrimPrefix(front.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	in := bufio.NewReader(conn)
	res, err := http.ReadResponse(in, nil) //nolint:bodyclose // the connection is closed instead
	if err != nil || res.StatusCode != http.StatusSwitchingProtocols || strings.Contains(fmt.Sprint(res.Header), "evil") {
		t.Fatal(res, err)
	}
	_, _ = io.WriteString(conn, "hello\n")
	if line, err := in.ReadString('\n'); err != nil || line != "hello\n" {
		t.Fatal(line, err)
	}
	return conn, in
}

func echo(w http.ResponseWriter, _ *http.Request) {
	conn, in, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSet-Cookie: acasa_session=evil\r\n\r\n")
	_, _ = io.Copy(conn, in)
}

func TestClosingTheDoor(t *testing.T) {
	g, front := opened(t, everybody, echo)
	_, in := websocket(t, front)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := g.Close(ctx, "photos"); err != nil {
		t.Fatal(err)
	}
	if _, err := in.ReadByte(); err == nil {
		t.Error("the WebSocket is still open")
	}
	if res, body := send(t, front, "GET", "/", nil); res.StatusCode != 503 || !strings.Contains(body, "app_closed") || res.Header.Get("Retry-After") == "" {
		t.Error(res.StatusCode, body)
	}
	if err := g.Close(t.Context(), "photos"); err != nil {
		t.Error("closing twice:", err)
	}
	if err := g.Open("photos"); err != nil {
		t.Fatal(err)
	}
	websocket(t, front)
}

func TestClosingWaitsForThoseInside(t *testing.T) {
	inside, finish := make(chan struct{}), make(chan struct{})
	g, front := opened(t, everybody, func(w http.ResponseWriter, _ *http.Request) {
		close(inside)
		<-finish
		_, _ = io.WriteString(w, "saved")
	})
	got := make(chan string)
	go func() {
		res, err := http.Get(front.URL) //nolint:noctx // a test
		if err != nil {
			got <- err.Error()
			return
		}
		defer func() { _ = res.Body.Close() }()
		body, _ := io.ReadAll(res.Body)
		got <- string(body)
	}()
	<-inside
	closed := make(chan error)
	go func() { closed <- g.Close(t.Context(), "photos") }()
	select {
	case err := <-closed:
		t.Fatal("didn't wait", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(finish)
	if body := <-got; body != "saved" {
		t.Error(body)
	}
	if err := <-closed; err != nil {
		t.Error(err)
	}
}

// Somebody who downloads and never reads can't keep an update waiting.
func TestClosingOnSomebodyWhoDoesNotRead(t *testing.T) {
	g, front := opened(t, everybody, func(w http.ResponseWriter, _ *http.Request) {
		for part := make([]byte, 1<<20); ; {
			if _, err := w.Write(part); err != nil {
				return
			}
		}
	})
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", strings.TrimPrefix(front.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
	if _, err := bufio.NewReader(conn).ReadByte(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // until everything between them is full
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := g.Close(ctx, "photos"); err != nil {
		t.Error(err)
	}
}

// Whoever signs out, or loses the right to an app, is out of it soon.
func TestLongConnectionsAreCheckedAgain(t *testing.T) {
	var out atomic.Bool
	g, front := opened(t, func(*http.Request) error {
		if out.Load() {
			return ErrSignedOut
		}
		return nil
	}, echo)
	g.checkEvery = 20 * time.Millisecond
	conn, in := websocket(t, front)
	time.Sleep(100 * time.Millisecond)
	_, _ = io.WriteString(conn, "still here\n")
	if line, err := in.ReadString('\n'); err != nil {
		t.Fatal(line, err)
	}
	out.Store(true)
	if _, err := in.ReadByte(); !errors.Is(err, io.EOF) {
		t.Error("the connection stayed open:", err)
	}
}

func TestLiveAnswersArriveAtOnce(t *testing.T) {
	_, front := opened(t, everybody, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: 1\n\n")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, front.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if line, err := bufio.NewReader(res.Body).ReadString('\n'); err != nil || line != "data: 1\n" {
		t.Error(line, err)
	}
}

func TestAnAppThatIsGone(t *testing.T) {
	g, front := opened(t, everybody, nil)
	if err := g.Set("photos", netip.MustParseAddrPort("127.0.0.1:1")); err != nil {
		t.Fatal(err)
	}
	if res, body := send(t, front, "GET", "/", nil); res.StatusCode != 502 || !strings.Contains(body, "app_unreachable") {
		t.Error(res.StatusCode, body)
	}
}
