package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/database"
)

// home is a server with Ana, an admin, Ion, a member, and Dan, who still has to
// choose a password.
type home struct {
	*Service
	t      *testing.T
	db     *database.DB
	people *accounts.Service
	first  uint16
	retry  time.Duration
}

func newHome(t *testing.T) *home {
	t.Helper()
	d, err := database.Open(t.Context(), filepath.Join(t.TempDir(), "acasa.db"), db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	h := &home{t: t, db: d, people: accounts.New(d, nil), first: freeRange(t), retry: 20 * time.Millisecond}
	now := time.Now().UnixMilli()
	for _, p := range []struct {
		name, role string
		mustChange int
	}{{"ana", "admin", 0}, {"ion", "member", 0}, {"dan", "member", 1}} {
		h.exec("INSERT INTO accounts (id, name, name_key, role, must_change_password, created_at) VALUES (?, ?, ?, ?, ?, ?)", p.name, p.name, p.name, p.role, p.mustChange, now)
		hash := sha256.Sum256([]byte(token(p.name)))
		h.exec("INSERT INTO sessions (id, token_hash, account_id, client, created_at, last_used_at) VALUES (?, ?, ?, '', ?, ?)", p.name, hash[:], p.name, now, now)
	}
	h.start()
	return h
}

func token(name string) string { return accounts.TokenPrefix + name }

func (h *home) exec(query string, args ...any) {
	h.t.Helper()
	err := h.db.Write(h.t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(h.t.Context(), query, args...)
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

// start is acasad starting, also again.
func (h *home) start() {
	s := NewService(h.db, h.people, netip.MustParseAddrPort("127.0.0.1:80"))
	s.first, s.last, s.retryPort, s.stopWithin = h.first, h.first+9, h.retry, 200*time.Millisecond
	s.Start(h.t.Context())
	h.t.Cleanup(s.Stop)
	h.Service = s
}

// freeRange returns the first of ten ports that nobody uses.
func freeRange(t *testing.T) uint16 {
	t.Helper()
	for range 100 {
		var raw [2]byte
		_, _ = rand.Read(raw[:])
		first := 20000 + (uint16(raw[0])<<8|uint16(raw[1]))%10000
		free := true
		for p := first; p < first+10 && free; p++ {
			ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", at(p))
			if free = err == nil; free {
				_ = ln.Close()
			}
		}
		if free {
			return first
		}
	}
	t.Fatal("no free ports")
	return 0
}

func at(port uint16) string { return "127.0.0.1:" + strconv.Itoa(int(port)) }

// testApp is a small web server in place of an app.
func testApp(t *testing.T, handler http.HandlerFunc) netip.AddrPort {
	t.Helper()
	behind := httptest.NewServer(handler)
	t.Cleanup(behind.Close)
	return netip.MustParseAddrPort(behind.Listener.Addr().String())
}

func hello(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") }

func (h *home) ok(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *home) add(app string, target netip.AddrPort) App {
	h.t.Helper()
	a, err := h.Add(h.t.Context(), app, target)
	h.ok(err)
	return a
}

// visit opens an app in the browser of somebody. Status 0 means that nobody answers.
func (h *home) visit(port uint16, name string, header http.Header) (status int, body string) {
	h.t.Helper()
	req, err := http.NewRequestWithContext(h.t.Context(), http.MethodGet, "http://"+at(port)+"/", nil)
	h.ok(err)
	for k, v := range header {
		req.Header[k] = v
	}
	if name != "" {
		req.AddCookie(&http.Cookie{Name: accounts.PlainCookie, Value: token(name)})
	}
	transport := &http.Transport{DisableKeepAlives: true}
	res, err := transport.RoundTrip(req)
	if err != nil {
		return 0, ""
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, strings.TrimSpace(string(raw))
}

func (h *home) want(port uint16, name string, status int, body string) {
	h.t.Helper()
	if got, text := h.visit(port, name, nil); got != status || !strings.Contains(text, body) {
		h.t.Errorf("%q gets %d %s, want %d %s", name, got, text, status, body)
	}
}

func TestTheLifeOfAnApp(t *testing.T) {
	h := newHome(t)
	target := testApp(t, hello)
	photos := h.add("photos", target)
	if photos.State != Closed || photos.Port != h.first {
		t.Error(photos)
	}
	h.want(photos.Port, "ana", 503, "app_closed")
	h.ok(h.Open(t.Context(), "photos"))
	h.want(photos.Port, "ana", 200, "hello")
	h.want(photos.Port, "ion", 403, "app_not_allowed")
	h.want(photos.Port, "dan", 401, "signed_out")
	h.want(photos.Port, "", 401, "signed_out")

	h.ok(h.Give(t.Context(), "photos", "ion"))
	h.want(photos.Port, "ion", 200, "hello")
	h.ok(h.Take(t.Context(), "photos", "ion"))
	h.want(photos.Port, "ion", 403, "app_not_allowed")

	notes := h.add("notes", testApp(t, hello))
	if notes.Port != h.first+1 {
		t.Error(notes)
	}
	h.ok(h.Give(t.Context(), "photos", "ion"))
	h.ok(h.Remove(t.Context(), "photos", time.Second))
	h.want(photos.Port, "ana", 0, "")
	if err := h.Open(t.Context(), "photos"); !errors.Is(err, accounts.ErrNotFound) {
		t.Error("a removed app can be opened:", err)
	}
	if music := h.add("music", target); music.Port != h.first+2 {
		t.Error("a new app got the port of a removed one", music)
	}
	again := h.add("photos", target)
	if again.Port != photos.Port || again.State != Closed {
		t.Error("the app came back as", again)
	}
	h.ok(h.Open(t.Context(), "photos"))
	h.want(again.Port, "ion", 403, "app_not_allowed") // it was given before the app was removed
	h.want(again.Port, "ana", 200, "hello")
}

// Otherwise a restart in the middle of an update would let people into a version
// that wasn't checked yet.
func TestADoorStaysAsItWasAfterARestart(t *testing.T) {
	h := newHome(t)
	photos, notes := h.add("photos", testApp(t, hello)), h.add("notes", testApp(t, hello))
	h.ok(errors.Join(h.Open(t.Context(), "photos"), h.Open(t.Context(), "notes"), h.Close(t.Context(), "photos", time.Second)))
	h.Stop()
	h.want(notes.Port, "ana", 0, "")
	h.start()
	time.Sleep(100 * time.Millisecond)
	h.want(photos.Port, "ana", 503, "app_closed")
	h.want(notes.Port, "ana", 200, "hello")
}

func TestStoppingWithAnOpenConnection(t *testing.T) {
	h := newHome(t)
	photos := h.add("photos", testApp(t, func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	h.ok(h.Open(t.Context(), "photos"))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+at(photos.Port), nil)
	h.ok(err)
	req.Header.Set("Authorization", "Bearer "+token("ana"))
	res, err := http.DefaultClient.Do(req)
	h.ok(err)
	defer func() { _ = res.Body.Close() }()
	start := time.Now()
	h.Stop()
	if took := time.Since(start); took > 5*time.Second {
		t.Error("stopping took", took)
	}
}

func TestTakingAnAppEndsOpenConnections(t *testing.T) {
	h := newHome(t)
	photos := h.add("photos", testApp(t, echo))
	h.ok(errors.Join(h.Open(t.Context(), "photos"), h.Give(t.Context(), "photos", "ion")))
	conn := h.stay(photos.Port, "ion")
	h.ok(h.Take(t.Context(), "photos", "ion"))
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Error("the connection stayed open:", err)
	}
}

func TestSigningOutEndsOpenConnections(t *testing.T) {
	h := newHome(t)
	photos := h.add("photos", testApp(t, echo))
	h.ok(errors.Join(h.Open(t.Context(), "photos"), h.Give(t.Context(), "photos", "ion")))
	h.people.OnEnd(h.Recheck)
	ion, ana := h.stay(photos.Port, "ion"), h.stay(photos.Port, "ana")
	h.ok(h.people.EndTokens(t.Context(), []string{token("ion")}))
	if _, err := io.Copy(io.Discard, ion); err != nil {
		t.Error("the connection stayed open:", err)
	}
	_ = ana.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, err := io.Copy(io.Discard, ana); err == nil {
		t.Error("the connection of somebody else ended too")
	}
}

// stay opens a WebSocket in an app and returns it once the app has answered.
func (h *home) stay(port uint16, name string) net.Conn {
	h.t.Helper()
	conn, err := (&net.Dialer{}).DialContext(h.t.Context(), "tcp", at(port))
	h.ok(err)
	h.t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second)) // far less than a minute
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: "+at(port)+"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nCookie: acasa_session="+token(name)+"\r\n\r\n")
	if _, err := conn.Read(make([]byte, 1)); err != nil {
		h.t.Fatal(err)
	}
	return conn
}

func TestAPortThatSomebodyElseHas(t *testing.T) {
	h := newHome(t)
	target := testApp(t, hello)
	other, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", at(h.first))
	h.ok(err)
	photos := h.add("photos", target)
	if photos.Port != h.first+1 {
		t.Error("the port is taken, but the app got", photos)
	}
	h.ok(h.Open(t.Context(), "photos"))
	h.Stop()
	_ = other.Close()
	other, err = (&net.ListenConfig{}).Listen(t.Context(), "tcp", at(photos.Port))
	h.ok(err)
	h.start()
	state := func(want State) {
		t.Helper()
		var list []App
		for range 100 {
			if list, err = h.List(t.Context(), accounts.Account{Role: accounts.Admin}); err == nil && len(list) == 1 && list[0].State == want {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Error(list, err, "want", want)
	}
	state(NoPort)
	_ = other.Close()
	state(Open)
	h.want(photos.Port, "ana", 200, "hello")

	// Who starts the app again doesn't wait for the next try.
	h.Stop()
	other, err = (&net.ListenConfig{}).Listen(t.Context(), "tcp", at(photos.Port))
	h.ok(err)
	h.retry = time.Hour
	h.start()
	state(NoPort)
	if got := h.add("photos", target); got.State != NoPort {
		t.Errorf("got %s", got.State)
	}
	_ = other.Close()
	if got := h.add("photos", target); got.State != Open {
		t.Errorf("got %s", got.State)
	}
	h.want(photos.Port, "ana", 200, "hello")
}

func TestWhatAnAppCanNotBe(t *testing.T) {
	h := newHome(t)
	for _, id := range []string{"", "Photos", "../x", "a b", "-a", strings.Repeat("a", 64)} {
		if _, err := h.Add(t.Context(), id, netip.MustParseAddrPort("127.0.0.1:9")); err == nil {
			t.Errorf("%q is an app", id)
		}
	}
	if _, err := h.Add(t.Context(), "photos", netip.MustParseAddrPort("192.168.1.2:80")); err == nil {
		t.Error("an app is on another computer")
	}
	if list, err := h.List(t.Context(), accounts.Account{Role: accounts.Admin}); err != nil || len(list) != 0 {
		t.Error(list, err)
	}
	for _, err := range []error{h.Give(t.Context(), "photos", "ion"), h.Close(t.Context(), "photos", 0), h.Remove(t.Context(), "photos", 0)} {
		if !errors.Is(err, accounts.ErrNotFound) {
			t.Error(err)
		}
	}
}

// An older acasa.db can hold an app that is gone, whose place has another one now.
func TestAnOldDoorNeverLeadsToAnotherApp(t *testing.T) {
	h := newHome(t)
	there := testApp(t, hello)
	old := h.add("photos", there)
	h.ok(h.Open(t.Context(), "photos"))
	h.ok(h.Give(t.Context(), "photos", "ion"))
	h.add("notes", there)
	if status, _ := h.visit(old.Port, "ion", nil); status == http.StatusOK {
		t.Error("the old door leads to the new app")
	}
	if list, err := h.List(t.Context(), accounts.Account{Role: accounts.Admin}); err != nil || len(list) != 1 || list[0].ID != "notes" {
		t.Error(list, err)
	}
}

// Many apps send a token of their own in Authorization, next to our cookie.
func TestTheTokenOfTheApp(t *testing.T) {
	h := newHome(t)
	photos := h.add("photos", testApp(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Header.Get("Authorization")+"|"+r.Header.Get("Cookie"))
	}))
	h.ok(h.Open(t.Context(), "photos"))
	if status, body := h.visit(photos.Port, "ana", http.Header{"Authorization": {"Bearer of-the-app"}}); status != 200 || body != "Bearer of-the-app|" {
		t.Error(status, body)
	}
}

func TestWhereSomebodySignsIn(t *testing.T) {
	for _, c := range []struct{ acasa, host, want string }{
		{"0.0.0.0:80", "acasa.local:8100", "http://acasa.local/?app=photos"},
		{"0.0.0.0:8080", "acasa.local:8100", "http://acasa.local:8080/?app=photos"},
		{"[::]:8080", "[fd00::1]:8100", "http://[fd00::1]:8080/?app=photos"},
		{"[::]:80", "[fd00::1]:8100", "http://[fd00::1]/?app=photos"},
		{"0.0.0.0:80", "other.example", "http://other.example/?app=photos"}, // a browser is there already when it sends this
		{"0.0.0.0:80", "", ""},
	} {
		s := &Service{acasa: netip.MustParseAddrPort(c.acasa)}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/?next=http://evil.example", nil)
		r.Host = c.host
		if got := s.signIn(r, "photos"); got != c.want {
			t.Errorf("%s at %s: sent to %s, want %s", c.host, c.acasa, got, c.want)
		}
	}
}

// What a provider writes counts only on its own way in, and only with its token.
func TestThroughAProvider(t *testing.T) {
	h := newHome(t)
	var got http.Header
	photos := h.add("photos", testApp(t, func(_ http.ResponseWriter, r *http.Request) { got = r.Header }))
	h.ok(h.Open(t.Context(), "photos"))
	phone := accounts.Peer{Provider: "wireguard", Realm: "home", Subject: "phone-1", Kind: accounts.Device, Name: "Phone"}
	h.ok(h.people.SetNetworkProvider(t.Context(), accounts.NetworkProvider{Provider: "wireguard", Enabled: true, NewPeople: accounts.Refuse, Realm: "home"}, ""))
	_, err := h.people.AddPeer(t.Context(), phone, "ion")
	h.ok(err)
	h.ok(h.Give(t.Context(), "photos", "ion"))
	session, err := h.people.SignInPeer(t.Context(), phone, "")
	h.ok(err)

	way := h.Through("photos", "https://acasa.tailnet.ts.net", func(r *http.Request) (accounts.Peer, error) {
		switch {
		case r.Header.Get("X-Acasa-Gateway-Token") != "secret":
			return accounts.Peer{}, ErrNotAllowed
		case r.Header.Get("X-Acasa-Peer-Ref") != "1":
			return accounts.Peer{}, nil
		}
		return phone, nil
	})
	var to string
	through := func(token, ref string) int {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		r.RemoteAddr = "@"
		r.Header = http.Header{"X-Acasa-Gateway-Token": {token}, "X-Acasa-Peer-Ref": {ref}, "Authorization": {"Bearer " + session}, "Accept": {"text/html"}}
		rec := httptest.NewRecorder()
		way.ServeHTTP(rec, r)
		to = rec.Header().Get("Location")
		return rec.Code
	}
	if through("secret", "1") != 200 {
		t.Fatal("the device can't open its app")
	}
	for name := range got {
		if strings.HasPrefix(name, "X-Acasa") || name == "Authorization" || name == "X-Forwarded-For" {
			t.Errorf("the app got %s", name)
		}
	}
	if through("wrong", "1") != 403 {
		t.Error("somebody else came in")
	}
	if through("secret", "2") != 303 || to != "https://acasa.tailnet.ts.net/?app=photos" {
		t.Error("somebody who has to sign in gets to", to)
	}
	forged := http.Header{"X-Acasa-Gateway-Token": {"secret"}, "X-Acasa-Peer-Ref": {"1"}, "Authorization": {"Bearer " + session}}
	if status, _ := h.visit(photos.Port, "", forged); status != 401 {
		t.Error("the session works without the provider:", status)
	}
}

func TestADeletedMemberIsOut(t *testing.T) {
	h := newHome(t)
	photos := h.add("photos", testApp(t, hello))
	h.ok(errors.Join(h.Open(t.Context(), "photos"), h.Give(t.Context(), "photos", "ion")))
	h.exec("DELETE FROM accounts WHERE id = 'ion'")
	h.want(photos.Port, "ion", 401, "signed_out")
	if list, err := h.People(t.Context(), "photos"); err != nil || len(list) != 0 {
		t.Error(list, err)
	}
}

// A website can point its name at this server. The gateway refuses unknown Host
// headers with 421 Misdirected Request before touching sessions or apps.
func TestAWebsiteThatPointsItsNameHere(t *testing.T) {
	h := newHome(t)
	visits := 0
	photos := h.add("photos", testApp(t, func(http.ResponseWriter, *http.Request) { visits++ }))
	h.ok(h.Open(t.Context(), "photos"))
	for _, accept := range []string{"*/*", "text/html"} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		r.Host = "evil.example:" + strconv.Itoa(int(photos.Port))
		r.Header.Set("Accept", accept)
		rec := httptest.NewRecorder()
		h.gate.Handler("photos").ServeHTTP(rec, r)
		if rec.Code != http.StatusMisdirectedRequest {
			t.Error(accept, rec.Code, rec.Body)
		}
	}
	if visits != 0 {
		t.Error("the website reached the app")
	}
}

// The sign-in page leads people only to a port that acasa holds. On any other,
// another program would receive their session.
func TestAPortIsNotOursBeforeItIsOpen(t *testing.T) {
	h := newHome(t)
	app := h.add("photos", testApp(t, hello))
	h.ok(h.Open(t.Context(), "photos"))
	h.Stop()
	other, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", at(app.Port))
	h.ok(err)
	defer func() { _ = other.Close() }()
	for range 50 {
		h.start()
		apps, err := h.List(t.Context(), accounts.Account{Role: accounts.Admin})
		h.ok(err)
		h.Stop()
		if apps[0].State != NoPort {
			t.Fatal("the port of another program is", apps[0].State)
		}
	}
}

func TestPortsOpenOnlyWhereAcasaListens(t *testing.T) {
	h := newHome(t)
	h.Stop()
	h.Service = NewService(h.db, h.people, netip.MustParseAddrPort("127.0.0.2:80"))
	h.Service.first, h.last = h.first, h.first+9
	t.Cleanup(h.Stop)
	app := h.add("photos", testApp(t, hello))
	for host, want := range map[string]bool{"127.0.0.2": true, "127.0.0.1": false} {
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", net.JoinHostPort(host, strconv.Itoa(int(app.Port))))
		if err == nil {
			_ = conn.Close()
		}
		if (err == nil) != want {
			t.Errorf("the port on %s: %v", host, err)
		}
	}
}

// The port of an app must not lead to acasa, or to an app and so in a circle.
func TestAnAppIsNeverBehindThePortOfAnother(t *testing.T) {
	h := newHome(t)
	for _, port := range []uint16{80, h.first, h.first + 9} {
		if _, err := h.Add(t.Context(), "photos", netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port)); err == nil {
			t.Error("an app was added at port", port)
		}
	}
}

// acasad can need some seconds for its own visitors. Nobody new may come in to an
// app meanwhile, and those inside have to end in their own time.
func TestAppsStopAsSoonAsAcasadDoes(t *testing.T) {
	h := newHome(t)
	h.add("photos", testApp(t, hello))
	h.ok(h.Open(t.Context(), "photos"))
	h.Stop()
	h.Service = NewService(h.db, h.people, netip.MustParseAddrPort("127.0.0.1:80"))
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	h.Start(ctx)
	t.Cleanup(h.Stop)
	until := func(want int) {
		t.Helper()
		status := -1
		for range 100 {
			if status, _ = h.visit(h.first, "ana", nil); status == want {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("status %d, want %d", status, want)
	}
	until(200)
	stop()
	until(0) // nobody answers
}

// A script in the page of an app can add a session cookie to the real one.
func TestASessionThatAScriptAdded(t *testing.T) {
	h := newHome(t)
	h.add("photos", testApp(t, hello))
	h.ok(h.Open(t.Context(), "photos"))
	h.want(h.first, "ana", 200, "hello")
	open := func(added string) (int, []string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+at(h.first)+"/files/ana", nil)
		h.ok(err)
		req.Header.Set("Cookie", "acasa_session="+added+"; acasa_session="+token("ana"))
		res, err := http.DefaultTransport.RoundTrip(req)
		h.ok(err)
		_ = res.Body.Close()
		return res.StatusCode, res.Header["Set-Cookie"]
	}
	if status, _ := open("other"); status != 200 {
		t.Error("a cookie that means nothing keeps Ana out:", status)
	}
	if status, gone := open(token("ion")); status != 401 || !slices.Contains(gone, "acasa_session=; Path=/files/ana; Max-Age=0") {
		t.Error("the added cookie stays:", status, gone)
	}
}
