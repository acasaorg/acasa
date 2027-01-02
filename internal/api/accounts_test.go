package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/activity"
	"github.com/acasaorg/acasa/internal/appstore"
	"github.com/acasaorg/acasa/internal/appstore/storetest"
	"github.com/acasaorg/acasa/internal/catalogue/testsign"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/doctor"
	"github.com/acasaorg/acasa/internal/gateway"
	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/live"
	"github.com/acasaorg/acasa/internal/mcp"
	"github.com/acasaorg/acasa/internal/metrics"
	"github.com/acasaorg/acasa/internal/notifications"
	"github.com/acasaorg/acasa/internal/pairing"
	"github.com/acasaorg/acasa/internal/remoteaccess"
	"github.com/acasaorg/acasa/internal/selfupdate"
	"github.com/acasaorg/acasa/internal/service"
	"github.com/acasaorg/acasa/internal/settings"
	"github.com/acasaorg/acasa/internal/storage"
)

// Random, because the check for leaked secrets reads the tests too.
var anaPassword, ionPassword, otherPassword = rand.Text(), rand.Text(), rand.Text()

type server struct {
	t             *testing.T
	handler       http.Handler
	routes        *routes
	jobs          *jobs.Service
	notifications *notifications.Service
	hub           *live.Hub
	db            *database.DB
	host          *storetest.Host // of the apps
	code          string
}

func newServer(t *testing.T) *server {
	t.Helper()
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	code, err := hostd.CreateSetupCode(dir)
	ok(err)
	host := hostd.New(dir, "1.0.0", nil, nil)
	socket := filepath.Join(t.TempDir(), "s.sock")
	ln, err := service.ListenUnix(t.Context(), socket, 0o660)
	ok(err)
	srv := grpc.NewServer(hostd.ServerOptions()...)
	hostdv1.RegisterHostServiceServer(srv, host)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("unix:"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	ok(err)
	t.Cleanup(func() { _ = conn.Close() })
	dbPath := filepath.Join(t.TempDir(), "acasa.db")
	d, err := database.Open(t.Context(), dbPath, db.Migrations())
	ok(err)
	t.Cleanup(func() { _ = d.Close() })

	mux := http.NewServeMux()
	people := accounts.New(d, hostdv1.NewHostServiceClient(conn))
	hub := &live.Hub{}
	news := selfupdate.New(selfupdate.Options{DB: d, Hub: hub, Host: hostdv1.NewHostServiceClient(conn), Accounts: people, Installed: "1.0.0", Folder: t.TempDir()})
	appHost := &storetest.Host{Site: storetest.NewSite(t, time.Now(), map[string]string{"uptime-kuma": "2.5.13"})}
	runner := appstore.NewRunner(appHost, appHost.Site.Source(), testsign.TrustedKeys(), hub)
	work := jobs.New(d, hub, append(runner.Kinds(), testJob, news.Kind())...)
	runner.UseJobs(work)
	news.UseJobs(work)
	t.Cleanup(work.Close)
	numbers := metrics.New(t.Context(), filepath.Join(t.TempDir(), "metrics.db"), hub)
	t.Cleanup(func() { _ = numbers.Close() })
	alerts := notifications.New(d, hub)
	t.Cleanup(alerts.Close)
	timeline := activity.New(work, hostdv1.NewHostServiceClient(conn), hub)
	apps := gateway.NewService(d, people, netip.MustParseAddrPort("127.0.0.1:80"))
	t.Cleanup(apps.Stop)
	runner.UseGate(apps)
	mcpSrv, err := mcp.NewWithDB(t.Context(), d)
	ok(err)
	serverCert, err := pairing.LoadOrCreateServerCert(filepath.Join(t.TempDir(), "pairing-certs"), "acasa", nil)
	ok(err)
	pairMgr, err := pairing.NewManagerWithDB(d, serverCert)
	ok(err)
	storeSvc, err := appstore.New(d)
	ok(err)
	docCfg := doctor.Config{
		DataDir:      filepath.Dir(dbPath),
		ConfigDir:    t.TempDir(),
		DatabasePath: dbPath,
		HostSocket:   socket,
		SelfHealthy:  true,
	}
	ok(mcp.RegisterDiagnosticTools(mcpSrv, mcp.DiagnosticDeps{
		Doctor:        docCfg,
		Metrics:       numbers,
		Activity:      timeline,
		Disks:         storage.Example,
		Notifications: alerts,
	}))
	services := Services{
		Accounts:      people,
		Activity:      timeline,
		Apps:          apps,
		Doctor:        docCfg,
		Jobs:          work,
		Live:          hub,
		MCP:           mcpSrv,
		Metrics:       numbers,
		Notifications: alerts,
		Pairing:       pairMgr,
		Disks:         storage.Example,
		RemoteAccess: remoteaccess.NewController(remoteaccess.ControllerOptions{
			DB:                    d,
			Hub:                   hub,
			HostTailscaledSockets: []string{},
			ProvisionControlPlane: func(ctx context.Context, serverURL, baseDomain string, headplaneEnabled bool) error {
				hp := "false"
				if headplaneEnabled {
					hp = "true"
				}
				envText := fmt.Sprintf("HEADSCALE_SERVER_URL=%s\nHEADSCALE_BASE_DOMAIN=%s\nHEADPLANE_ENABLED=%s\n", serverURL, baseDomain, hp)
				_, err := storeSvc.InstallFromCatalogue(ctx, "headscale", appstore.InstallInput{EnvText: envText})
				return err
			},
		}),
		Settings:  settings.New(d),
		Specs:     metrics.FakeSpecs,
		Store:     storeSvc,
		AppRunner: runner,
		Updates:   news,
	}
	Register(mux, services)
	root := http.NewServeMux()
	root.Handle("/mcp", mcpSrv)
	root.Handle("/", Protect(mux))
	return &server{t: t, handler: root, routes: &routes{Services: services}, code: code, jobs: work, notifications: alerts, hub: hub, db: d, host: appHost}
}

// request is one call. What isn't set stays out of it.
type request struct {
	method, path, body string
	host               string
	token              string
	cookies            []*http.Cookie
	headers            map[string]string
	https              bool
}

type answer struct {
	*httptest.ResponseRecorder
	json map[string]any
}

func (s *server) send(r request) answer {
	s.t.Helper()
	req := httptest.NewRequestWithContext(s.t.Context(), r.method, r.path, strings.NewReader(r.body))
	req.Header.Set("Content-Type", "application/json")
	if r.https {
		req.TLS = &tls.ConnectionState{}
	}
	if r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	for _, c := range r.cookies {
		req.AddCookie(c)
	}
	for k, v := range r.headers {
		req.Header.Set(k, v)
	}
	if r.host != "" {
		req.Host = r.host
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	a := answer{ResponseRecorder: rec}
	_ = json.Unmarshal(rec.Body.Bytes(), &a.json)
	return a
}

func (s *server) want(a answer, status int, code string) {
	s.t.Helper()
	got, _ := a.json["code"].(string)
	if a.Code != status || got != code {
		s.t.Errorf("got %d %s, want %d %q", a.Code, a.Body, status, code)
	}
}

func fields(pairs ...any) string {
	m := map[string]any{}
	for i := 0; i < len(pairs); i += 2 {
		m[pairs[i].(string)] = pairs[i+1]
	}
	raw, _ := json.Marshal(m)
	return string(raw)
}

func (s *server) signIn(name, password string) (token string) {
	s.t.Helper()
	a := s.send(request{method: "POST", path: "/api/v1/session", body: fields("name", name, "password", password, "want_token", true)})
	s.want(a, 200, "")
	token, _ = a.json["token"].(string)
	return token
}

// family has Ana, an admin, Ion, a member, and Dan, who has only his first password.
func family(t *testing.T) (s *server, ana, ion, dan string) {
	t.Helper()
	s = newServer(t)
	a := s.send(request{method: "POST", path: "/api/v1/setup", body: fields("code", s.code, "name", "Ana", "password", anaPassword, "want_token", true)})
	s.want(a, 200, "")
	ana = a.json["token"].(string)
	for _, name := range []string{"Ion", "Dan"} {
		s.want(s.send(request{method: "POST", path: "/api/v1/accounts", token: ana, body: fields("name", name, "password", ionPassword)}), 201, "")
	}
	ion = s.signIn("Ion", ionPassword)
	s.want(s.send(request{method: "POST", path: "/api/v1/password/change", token: ion, body: fields("old_password", ionPassword, "new_password", otherPassword)}), 204, "")
	return s, ana, ion, s.signIn("Dan", ionPassword)
}

// Every route, also those that will be added later.
func TestWhoMayUseWhichRoute(t *testing.T) {
	s, ana, ion, dan := family(t)
	who := []struct {
		name, token string
		reaches     map[string]bool
		code        string
	}{
		{"a stranger", "", map[string]bool{"everybody": true}, "signed_out"},
		{"a wrong token", "acasa_" + rand.Text(), map[string]bool{"everybody": true}, "signed_out"},
		{"a member with a first password", dan, map[string]bool{"everybody": true, "first-password": true}, "must_change_password"},
		{"a member", ion, map[string]bool{"everybody": true, "first-password": true, "signed-in": true}, "admins_only"},
		{"an admin", ana, map[string]bool{"everybody": true, "first-password": true, "signed-in": true, "admins": true}, ""},
	}
	n := 0
	for path, item := range Register(http.NewServeMux(), Services{}).Paths {
		for method, op := range map[string]any{"GET": item.Get, "POST": item.Post, "PUT": item.Put, "PATCH": item.Patch, "DELETE": item.Delete} {
			raw, _ := json.Marshal(op)
			var o map[string]any
			_ = json.Unmarshal(raw, &o)
			if o == nil || o["operationId"] == "sign-out" || o["operationId"] == "watch-events" { // one ends the sessions of this test, the other never ends
				continue
			}
			n++
			audience, _ := o["x-audience"].(string)
			for _, w := range who {
				// The empty body is refused, but only after the question who asks.
				a := s.send(request{method: method, path: strings.ReplaceAll(path, "{id}", "unknown"), token: w.token})
				code, _ := a.json["code"].(string)
				refused := code == "signed_out" || code == "must_change_password" || code == "admins_only"
				if refused == w.reaches[audience] || (refused && code != w.code) {
					t.Errorf("%s %s for %s: %s gets %d %s", method, path, audience, w.name, a.Code, a.Body)
				}
			}
		}
	}
	if n < 10 {
		t.Errorf("only %d routes were tested", n)
	}
}

func TestARouteNeedsAnAudience(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a route without an audience was accepted")
		}
	}()
	(&routes{mux: http.NewServeMux()}).handle(0, "/x", nil)
}

func TestRoutesOutsideHumaAskToo(t *testing.T) {
	s, ana, ion, _ := family(t)
	mux := http.NewServeMux()
	s.routes.mux = mux
	s.routes.handle(admins, "GET /files", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(callerOf(r.Context()).session.Account.Name))
	})
	for token, want := range map[string]int{"": 401, ion: 403, ana: 200} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/files", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != want || (want == 200 && rec.Body.String() != "Ana") {
			t.Errorf("got %d %s, want %d", rec.Code, rec.Body, want)
		}
	}
}

func TestBrowsersGetACookie(t *testing.T) {
	s, _, _, _ := family(t)
	body := fields("name", "Ana", "password", anaPassword)
	for _, https := range []bool{false, true} {
		a := s.send(request{method: "POST", path: "/api/v1/session", body: body, https: https})
		s.want(a, 200, "")
		if a.json["token"] != nil {
			t.Error("a script in the browser can read the token")
		}
		cookies := a.Result().Cookies()
		if len(cookies) != 1 {
			t.Fatalf("got %v", a.Header())
		}
		c := cookies[0]
		if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" || c.Secure != https || strings.HasPrefix(c.Name, "__Host-") != https {
			t.Errorf("https %v: %s", https, a.Header().Get("Set-Cookie"))
		}
		me := request{method: "GET", path: "/api/v1/session", cookies: cookies, https: https}
		s.want(s.send(me), 200, "")
		me.https = !https
		s.want(s.send(me), 401, "signed_out")

		out := s.send(request{method: "DELETE", path: "/api/v1/session", cookies: cookies, https: https})
		s.want(out, 204, "")
		if gone := out.Result().Cookies(); len(gone) != 1 || gone[0].Name != c.Name || gone[0].MaxAge >= 0 {
			t.Errorf("the cookie stays: %v", out.Header())
		}
		me.https = https
		s.want(s.send(me), 401, "signed_out")
	}
	if a := s.send(request{method: "POST", path: "/api/v1/session", body: fields("name", "Ana", "password", anaPassword, "want_token", true)}); a.Header().Get("Set-Cookie") != "" {
		t.Error("an app got a cookie too")
	}
}

func TestOtherWebsites(t *testing.T) {
	s, _, _, _ := family(t)
	signIn := s.send(request{method: "POST", path: "/api/v1/session", body: fields("name", "Ana", "password", anaPassword)})
	for _, headers := range []map[string]string{
		{"Sec-Fetch-Site": "cross-site"},
		{"Sec-Fetch-Site": "same-site"},     // an app on another port
		{"Origin": "http://example.com:81"}, // an old browser
	} {
		r := request{method: "DELETE", path: "/api/v1/session", cookies: signIn.Result().Cookies(), headers: headers}
		s.want(s.send(r), 403, "other_site")
	}
	r := request{method: "DELETE", path: "/api/v1/session", cookies: signIn.Result().Cookies(), headers: map[string]string{"Sec-Fetch-Site": "same-origin"}}
	s.want(s.send(r), 204, "")
}

func TestProblems(t *testing.T) {
	s, ana, _, _ := family(t)
	const accountsPath = "/api/v1/accounts"
	s.want(s.send(request{method: "POST", path: accountsPath, token: ana, body: fields("name", "ana", "password", otherPassword)}), 409, "name_taken")
	s.want(s.send(request{method: "POST", path: accountsPath, token: ana, body: fields("name", "Eva", "password", "short")}), 422, "password_too_short")
	s.want(s.send(request{method: "DELETE", path: accountsPath + "/unknown", token: ana}), 404, "not_found")
	s.want(s.send(request{method: "GET", path: "/api/v1/unknown", token: ana}), 404, "no_such_request")
	s.want(s.send(request{method: "POST", path: "/api/v1/setup", body: fields("code", s.code, "name", "Eve", "password", otherPassword)}), 409, "already_claimed")

	me := s.send(request{method: "GET", path: "/api/v1/session", token: ana})
	s.want(s.send(request{method: "DELETE", path: accountsPath + "/" + me.json["id"].(string), token: ana}), 409, "is_admin")

	// A wrong request says where it is wrong, but never repeats a password.
	long := strings.Repeat("secret-", 200)
	for _, body := range []string{fields("name", "Eva", "password", long), `{"name":"Eva","password":["` + otherPassword + `"]}`} {
		a := s.send(request{method: "POST", path: accountsPath, token: ana, body: body})
		s.want(a, 422, "bad_request")
		if !strings.Contains(a.Body.String(), "body.password") || strings.Contains(a.Body.String(), "secret-") || strings.Contains(a.Body.String(), otherPassword) {
			t.Error(a.Body)
		}
	}
	s.want(s.send(request{method: "POST", path: accountsPath, token: ana, body: fields("name", strings.Repeat("x", 2<<20))}), 413, "too_large")

	for range 5 {
		s.want(s.send(request{method: "POST", path: "/api/v1/session", body: fields("name", "Ana", "password", otherPassword)}), 403, "wrong_name_or_password")
	}
	a := s.send(request{method: "POST", path: "/api/v1/session", body: fields("name", "Ana", "password", anaPassword)})
	s.want(a, 429, "too_many_attempts")
	if a.json["retry_after_seconds"] != 60.0 || a.Header().Get("Retry-After") != "60" {
		t.Errorf("got %s %v", a.Body, a.Header())
	}
}

func TestTheAddressIsNeverTakenFromAHeader(t *testing.T) {
	s, _, _, _ := family(t)
	for i := range 6 {
		a := s.send(request{
			method: "POST", path: "/api/v1/session", body: fields("name", "Ana", "password", otherPassword),
			headers: map[string]string{"X-Forwarded-For": "10.0.0." + string(rune('1'+i)), "Forwarded": "for=10.0.0.1"},
		})
		if (i == 5) != (a.Code == http.StatusTooManyRequests) {
			t.Errorf("attempt %d: %d", i+1, a.Code)
		}
	}
	for in, want := range map[string]string{
		"192.168.1.5:1234": "192.168.1.5", "[::ffff:192.168.1.5]:1": "192.168.1.5", "[fe80::1%eth0]:99": "fe80::1", "@": "@",
	} {
		if got := address(in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

func TestNoAnswerIsKept(t *testing.T) {
	s, ana, _, _ := family(t)
	a := s.send(request{method: "GET", path: "/api/v1/accounts", token: ana})
	if a.Header().Get("Cache-Control") != "no-store" || !bytes.Contains(a.Body.Bytes(), []byte(`"Ion"`)) {
		t.Errorf("got %v %s", a.Header(), a.Body)
	}
}

// Who may use what, written down a second time. A change here is a decision.
func TestTheAudienceOfEveryRoute(t *testing.T) {
	want := strings.Fields(`
		change-password:first-password claim-device-pairing:everybody claim-server:everybody connect-remote-access:admins create-custom-app:admins create-mcp-token:admins create-member:admins create-notification-channel:admins delete-alert:signed-in delete-app:admins delete-member:admins delete-notification-channel:admins disconnect-remote-access:admins
		end-session:signed-in export-app-configs:admins get-backups-status:admins get-diag:admins get-doctor:admins get-health:everybody get-host-network:admins get-https:everybody get-mcp:admins get-me:first-password get-my-preferences:signed-in get-past-metrics:admins get-remote-access-config:admins get-remote-access-status:signed-in get-server-settings:signed-in get-setup:everybody get-store-app:signed-in get-system-specs:signed-in get-updates:admins give-app:admins import-app-configs:admins inspect-app-compose:admins install-store-app:admins
		list-accounts:admins list-activity:admins list-alert-deliveries:admins list-alerts:signed-in list-app-people:admins list-apps:signed-in list-devices:signed-in list-disks:admins list-jobs:signed-in list-notification-channels:admins list-sessions:signed-in list-store-apps:signed-in look-for-updates:admins mark-alert-read:signed-in mark-all-alerts-read:signed-in poll-device-pairing:signed-in rename-account:admins reset-member:admins revoke-device:signed-in revoke-mcp-token:admins rollback-app:admins
		save-app-config:admins save-my-preferences:signed-in saw-update-result:admins set-mcp:admins set-update-settings:admins sign-in:everybody sign-out:everybody start-app-job:admins start-device-pairing:signed-in start-update:admins stop-update:admins take-app:admins test-notification-channel:admins uninstall-app:admins update-notification-channel:admins update-server-settings:admins watch-events:signed-in`)
	var got []string
	for _, item := range Register(http.NewServeMux(), Services{}).Paths {
		for _, op := range []*huma.Operation{item.Get, item.Post, item.Put, item.Patch, item.Delete, item.Head, item.Options, item.Trace} {
			if op != nil {
				got = append(got, fmt.Sprintf("%s:%v", op.OperationID, op.Extensions["x-audience"]))
			}
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

func TestErrorsRepeatNothing(t *testing.T) {
	s := newServer(t)
	for _, body := range []string{`{"name":"a","password":8675309867e999}`, `{"name":"a","password":"b","8675309":1}`, `{"name":"a","password":"8675309`, `8675309`} {
		a := s.send(request{method: "POST", path: "/api/v1/session", body: body})
		if a.Code < 400 || strings.Contains(a.Body.String(), "8675309") {
			t.Errorf("%s: %d %s", body, a.Code, a.Body)
		}
	}
}

// A shared browser: whoever signs in takes the place of the person before.
func TestSigningInEndsTheSessionBefore(t *testing.T) {
	s, ana, _, _ := family(t)
	signIn := func(name, text string, cookies []*http.Cookie) []*http.Cookie {
		t.Helper()
		a := s.send(request{method: "POST", path: "/api/v1/session", body: fields("name", name, "password", text), cookies: cookies})
		s.want(a, 200, "")
		return a.Result().Cookies()
	}
	me := func(cookies []*http.Cookie) answer {
		return s.send(request{method: "GET", path: "/api/v1/session", cookies: cookies})
	}
	first := signIn("Ana", anaPassword, nil)
	s.want(s.send(request{method: "POST", path: "/api/v1/session", body: fields("name", "Ion", "password", "wrong wrong wrong"), cookies: first}), 403, "wrong_name_or_password")
	s.want(me(first), 200, "") // nothing changed
	second := signIn("Ion", otherPassword, first)
	s.want(me(first), 401, "signed_out")
	s.want(me(second), 200, "")
	s.want(s.send(request{method: "GET", path: "/api/v1/session", token: ana}), 200, "") // her other devices stay
}

// A script in the page of an app can add a session cookie next to the real one,
// for a longer path. The browser sends both, and the added one first.
// web/e2e tries it in a real browser, also for the whole name of the server.
func TestASessionThatAScriptAdded(t *testing.T) {
	s, _, _, _ := family(t)
	ion := s.signIn("Ion", otherPassword)
	home, _ := url.Parse("http://acasa/api/v1/session")
	for _, path := range []string{"/api", "/api/", "/api/v1/", "/api/v1/session"} {
		browser, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		ask := func(method, body string) answer {
			a := s.send(request{method: method, path: home.Path, body: body, cookies: browser.Cookies(home), host: home.Host})
			browser.SetCookies(home, a.Result().Cookies())
			return a
		}
		s.want(ask("POST", fields("name", "Ana", "password", anaPassword)), 200, "")
		browser.SetCookies(home, []*http.Cookie{{Name: accounts.PlainCookie, Value: ion, Path: path}}) //nolint:gosec // as a script does

		s.want(ask("GET", ""), 401, "signed_out") // neither Ion nor a guess
		a := ask("GET", "")
		s.want(a, 200, "")
		if a.json["name"] != "Ana" {
			t.Errorf("after a cookie for %s: %s", path, a.Body)
		}
	}
}

// Signing out must hold for whoever comes to this computer next.
func TestSigningOutWithSeveralCookies(t *testing.T) {
	s, ana, ion, _ := family(t)
	cookie := func(value string) *http.Cookie { return &http.Cookie{Name: accounts.PlainCookie, Value: value} }
	for name, cookies := range map[string][]*http.Cookie{
		"one that means nothing": {cookie("x"), cookie(ana)},
		"one of somebody else":   {cookie(ion), cookie(ana)},
	} {
		if name == "one of somebody else" {
			ana = s.signIn("Ana", anaPassword)
			cookies[1] = cookie(ana)
		}
		a := s.send(request{method: "DELETE", path: "/api/v1/session", cookies: cookies})
		s.want(a, 204, "")
		if gone := a.Result().Cookies(); len(gone) != 1 || gone[0].Name != accounts.PlainCookie || gone[0].Path != "/" || gone[0].Domain != "" || gone[0].MaxAge >= 0 {
			t.Errorf("%s: the real cookie stays: %v", name, a.Header())
		}
		for _, c := range cookies {
			s.want(s.send(request{method: "GET", path: "/api/v1/session", token: c.Value}), 401, "signed_out")
		}
	}
}

func TestSigningInWithSeveralCookies(t *testing.T) {
	s, ana, ion, _ := family(t)
	for _, first := range []string{"Ana", "Ion"} {
		cookies := []*http.Cookie{{Name: accounts.PlainCookie, Value: ana}, {Name: accounts.PlainCookie, Value: ion}}
		if first == "Ion" {
			slices.Reverse(cookies)
		}
		a := s.send(request{method: "POST", path: "/api/v1/session", body: fields("name", "Ana", "password", anaPassword), cookies: cookies})
		s.want(a, 200, "")
		for _, c := range cookies {
			s.want(s.send(request{method: "GET", path: "/api/v1/session", token: c.Value}), 401, "signed_out")
		}
		ana, ion = s.signIn("Ana", anaPassword), s.signIn("Ion", otherPassword)
	}
}

func TestWhichOfSeveralCookiesCounts(t *testing.T) {
	s, ana, ion, _ := family(t)
	again := s.signIn("Ana", anaPassword)
	me := func(status int, want string, values ...string) answer {
		t.Helper()
		r := request{method: "GET", path: "/api/v1/session"}
		for _, value := range values {
			r.cookies = append(r.cookies, &http.Cookie{Name: accounts.PlainCookie, Value: value})
		}
		a := s.send(r)
		if name, _ := a.json["name"].(string); a.Code != status || name != want {
			t.Errorf("got %d %s, want %d %s", a.Code, a.Body, status, want)
		}
		return a
	}
	me(200, "Ana", "x", "acasa_x", ana, "acasa_y") // only one means something
	me(200, "Ana", ana, again)                     // the same person
	if a := me(401, "", ion, ana); len(a.Result().Cookies()) == 0 {
		t.Error("nothing removes the added one")
	}
	me(401, "", ana, ion)
	var many []string
	for i := range 1000 {
		many = append(many, fmt.Sprint("acasa_", i))
	}
	me(400, "", append(many, ana)...)

	// Whoever signs in with a password is right, and the added one means nothing any more.
	a := s.send(request{method: "POST", path: "/api/v1/session", body: fields("name", "Ana", "password", anaPassword), cookies: []*http.Cookie{
		{Name: accounts.PlainCookie, Value: ion}, {Name: accounts.PlainCookie, Value: ana},
	}})
	s.want(a, 200, "")
	me(200, "Ana", ion, a.Result().Cookies()[0].Value)
}
