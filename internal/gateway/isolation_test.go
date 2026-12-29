package gateway

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acasaorg/acasa/internal/accounts"
)

func TestUnknownHostRefusedWith421(t *testing.T) {
	h := newHome(t)
	photos := h.add("photos", testApp(t, hello))
	h.ok(h.Open(t.Context(), "photos"))

	// Unknown Host -> 421 JSON for non-browser, 421 link-free HTML for browser.
	reqJSON, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+at(photos.Port)+"/", nil)
	reqJSON.Host = "evil.example:" + strings.Split(at(photos.Port), ":")[1]
	reqJSON.AddCookie(&http.Cookie{Name: accounts.PlainCookie, Value: token("ana")})
	res, err := http.DefaultTransport.RoundTrip(reqJSON)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusMisdirectedRequest || !strings.Contains(string(raw), `"unknown_host"`) {
		t.Fatalf("non-browser unknown Host got %d %s, want 421 unknown_host", res.StatusCode, raw)
	}

	reqPage, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+at(photos.Port)+"/", nil)
	reqPage.Host = "evil.example:8100"
	reqPage.Header.Set("Accept", "text/html")
	resPage, err := http.DefaultTransport.RoundTrip(reqPage)
	if err != nil {
		t.Fatal(err)
	}
	pageRaw, _ := io.ReadAll(resPage.Body)
	_ = resPage.Body.Close()
	pageText := string(pageRaw)
	if resPage.StatusCode != http.StatusMisdirectedRequest || !strings.Contains(pageText, "evil.example:8100") ||
		!strings.Contains(pageText, "acasa doesn't know this address yet") || strings.Contains(pageText, "<a ") {
		t.Fatalf("browser unknown Host got %d %s", resPage.StatusCode, pageText)
	}

	// Admin adds extra host -> now accepted (case-insensitive, trailing dot).
	h.SetExtraHosts([]string{"nas.lan"})
	reqAllowed, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+at(photos.Port)+"/", nil)
	reqAllowed.Host = "NAS.LAN.:" + strings.Split(at(photos.Port), ":")[1]
	reqAllowed.AddCookie(&http.Cookie{Name: accounts.PlainCookie, Value: token("ana")})
	resAllowed, err := http.DefaultTransport.RoundTrip(reqAllowed)
	if err != nil {
		t.Fatal(err)
	}
	bodyAllowed, _ := io.ReadAll(resAllowed.Body)
	_ = resAllowed.Body.Close()
	if resAllowed.StatusCode != http.StatusOK || string(bodyAllowed) != "hello" {
		t.Fatalf("admin extra host got %d %s, want 200 hello", resAllowed.StatusCode, bodyAllowed)
	}

	// Provider hosts count ONLY for requests arriving through that provider.
	h.SetProviderHosts("photos", "tailscale", []string{"https://photos.tailnet.ts.net"})
	reqProvOnLAN, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+at(photos.Port)+"/", nil)
	reqProvOnLAN.Host = "photos.tailnet.ts.net"
	reqProvOnLAN.AddCookie(&http.Cookie{Name: accounts.PlainCookie, Value: token("ana")})
	resLAN, err := http.DefaultTransport.RoundTrip(reqProvOnLAN)
	if err != nil {
		t.Fatal(err)
	}
	_ = resLAN.Body.Close()
	if resLAN.StatusCode != http.StatusMisdirectedRequest {
		t.Fatalf("provider host on LAN got %d, want 421", resLAN.StatusCode)
	}

	// ThroughProvider("photos", "tailscale", ...) accepts its own host and rejects another provider's host.
	through := h.ThroughProvider("photos", "tailscale", func(*http.Request) (accounts.Peer, error) {
		return accounts.Peer{}, nil
	})
	recOK := httptest.NewRecorder()
	reqTS := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://photos.tailnet.ts.net/", nil)
	reqTS.TLS = &tls.ConnectionState{}
	reqTS.AddCookie(&http.Cookie{Name: accounts.SecureCookie, Value: token("ana")})
	through.ServeHTTP(recOK, reqTS)
	if recOK.Code != http.StatusOK {
		t.Fatalf("Tailscale provider host through Tailscale got %d %s, want 200", recOK.Code, recOK.Body.String())
	}
	recWrong := httptest.NewRecorder()
	reqWrong := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://other.example.org/", nil)
	reqWrong.TLS = &tls.ConnectionState{}
	reqWrong.AddCookie(&http.Cookie{Name: accounts.SecureCookie, Value: token("ana")})
	through.ServeHTTP(recWrong, reqWrong)
	if recWrong.Code != http.StatusMisdirectedRequest {
		t.Fatalf("wrong host through Tailscale got %d, want 421", recWrong.Code)
	}
}

func TestCrossAppOriginEnforcement(t *testing.T) {
	g, front := opened(t, everybody, hello)
	frontOrigin := front.URL
	g.SetPolicy("photos", AppPolicy{AllowedOrigins: []string{"https://sso.example.org"}})

	cases := []struct {
		name   string
		method string
		origin string
		ws     bool
		want   int
	}{
		{"same origin POST allowed", http.MethodPost, frontOrigin, false, http.StatusOK},
		{"no origin POST allowed", http.MethodPost, "", false, http.StatusOK},
		{"other app port POST refused", http.MethodPost, "http://127.0.0.1:8199", false, http.StatusForbidden},
		{"null origin POST refused", http.MethodPost, "null", false, http.StatusForbidden},
		{"listed exception POST allowed", http.MethodPost, "https://sso.example.org", false, http.StatusOK},
		{"cross-origin WebSocket refused", http.MethodGet, "http://127.0.0.1:8199", true, http.StatusForbidden},
		{"null origin WebSocket refused", http.MethodGet, "null", true, http.StatusForbidden},
		{"plain cross-origin GET allowed", http.MethodGet, "http://127.0.0.1:8199", false, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hdr := http.Header{}
			if tc.origin != "" {
				hdr.Set("Origin", tc.origin)
			}
			if tc.ws {
				hdr.Set("Upgrade", "websocket")
				hdr.Set("Connection", "Upgrade")
			}
			res, body := send(t, front, tc.method, "/", hdr)
			if res.StatusCode != tc.want {
				t.Fatalf("got %d %s, want %d", res.StatusCode, body, tc.want)
			}
		})
	}
}

func TestSealedCookiesCrossAppCrossAccountAndPlainDrop(t *testing.T) {
	sealer := NewRandomSealer()
	var currentAccount string

	var gotPhotosCookies, gotNotesCookies string
	photosBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPhotosCookies = r.Header.Get("Cookie")
		switch r.URL.Path {
		case "/login":
			w.Header().Add("Set-Cookie", "session=ana-secret; Path=/; HttpOnly; Domain=example.org")
			w.Header().Add("Set-Cookie", "__Host-sid=host-secret; Path=/; HttpOnly; Secure")
			w.Header().Add("Set-Cookie", "sessionid-abc=syncthing-sess; Path=/")
			w.Header().Add("Set-Cookie", "CSRF-Token-1=readable-csrf; Path=/")
		case "/logout":
			// Deletion without HttpOnly must still delete the sealed cookie by name!
			w.Header().Add("Set-Cookie", "session=; Path=/; Max-Age=-1")
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(photosBackend.Close)

	notesBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotNotesCookies = r.Header.Get("Cookie")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(notesBackend.Close)

	g := New(Options{
		Authenticate: func(*http.Request, string) (string, error) { return currentAccount, nil },
		Sealer:       sealer,
	})
	g.SetPolicy("photos", AppPolicy{
		SealedCookies:   []string{"sessionid-*"},
		ReadableCookies: []string{"CSRF-Token-*"},
	})
	if err := g.Set("photos", netip.MustParseAddrPort(photosBackend.Listener.Addr().String())); err != nil {
		t.Fatal(err)
	}
	if err := g.Open("photos"); err != nil {
		t.Fatal(err)
	}
	if err := g.Set("notes", netip.MustParseAddrPort(notesBackend.Listener.Addr().String())); err != nil {
		t.Fatal(err)
	}
	if err := g.Open("notes"); err != nil {
		t.Fatal(err)
	}

	photosFront := httptest.NewServer(g.Handler("photos"))
	t.Cleanup(photosFront.Close)
	notesFront := httptest.NewServer(g.Handler("notes"))
	t.Cleanup(notesFront.Close)

	// Ana logs into photos -> HttpOnly and listed cookies are sealed, Domain is stripped, readable passes unchanged.
	currentAccount = "ana"
	res, _ := send(t, photosFront, http.MethodGet, "/login", nil)
	setCookies := res.Header.Values("Set-Cookie")
	var jar []string
	var sealedSessionCookie string
	for _, sc := range setCookies {
		if strings.Contains(strings.ToLower(sc), "domain=") {
			t.Fatalf("Domain attribute was not stripped: %s", sc)
		}
		pair, _, _ := strings.Cut(sc, ";")
		if strings.HasPrefix(pair, "acasa_app_photos_session=") {
			sealedSessionCookie = pair
			if strings.Contains(sc, "ana-secret") {
				t.Fatalf("plaintext cookie leaked in sealed Set-Cookie: %s", sc)
			}
		}
		if strings.HasPrefix(pair, "acasa_app_photos_sessionid-abc=") && !strings.Contains(sc, "HttpOnly") {
			t.Fatalf("listed sealed cookie did not force HttpOnly: %s", sc)
		}
		if strings.HasPrefix(pair, "__Host-acasa_app_photos_sid=") && strings.Contains(sc, "host-secret") {
			t.Fatalf("__Host- prefix cookie leaked plaintext: %s", sc)
		}
		jar = append(jar, pair)
	}
	if sealedSessionCookie == "" {
		t.Fatalf("expected sealed session cookie, got %v", setCookies)
	}

	// Ana visits photos again WITH a forged plain cookie "session=forged" AND "sessionid-abc=forged".
	// Gateway must unseal Ana's real cookies, drop the forged plain cookies, and drop the __acct marker!
	cookieLine := strings.Join(jar, "; ") + "; session=forged; sessionid-abc=forged"
	send(t, photosFront, http.MethodGet, "/", http.Header{"Cookie": {cookieLine}})
	if !strings.Contains(gotPhotosCookies, "session=ana-secret") ||
		!strings.Contains(gotPhotosCookies, "__Host-sid=host-secret") ||
		!strings.Contains(gotPhotosCookies, "sessionid-abc=syncthing-sess") ||
		!strings.Contains(gotPhotosCookies, "CSRF-Token-1=readable-csrf") {
		t.Fatalf("app did not receive expected unsealed cookies: %q", gotPhotosCookies)
	}
	if strings.Contains(gotPhotosCookies, "forged") || strings.Contains(gotPhotosCookies, "__acct") {
		t.Fatalf("forged plain cookie or marker leaked to app: %q", gotPhotosCookies)
	}

	// Another app ("notes") receiving the same browser Cookie jar MUST NEVER see photos' sealed cookies!
	send(t, notesFront, http.MethodGet, "/", http.Header{"Cookie": {sealedSessionCookie + "; CSRF-Token-1=readable-csrf"}})
	if strings.Contains(gotNotesCookies, "session") || strings.Contains(gotNotesCookies, "ana-secret") {
		t.Fatalf("notes app received photos sealed cookie: %q", gotNotesCookies)
	}
	if !strings.Contains(gotNotesCookies, "CSRF-Token-1=readable-csrf") {
		t.Fatalf("readable cookie did not pass through: %q", gotNotesCookies)
	}

	// Another account ("ion") sending Ana's sealed cookie to photos MUST NOT unseal Ana's session!
	currentAccount = "ion"
	send(t, photosFront, http.MethodGet, "/", http.Header{"Cookie": {sealedSessionCookie}})
	if strings.Contains(gotPhotosCookies, "ana-secret") || strings.Contains(gotPhotosCookies, "session=") {
		t.Fatalf("ion received ana's sealed cookie: %q", gotPhotosCookies)
	}

	// Logout deletion without HttpOnly still deletes the sealed cookie name!
	currentAccount = "ana"
	resOut, _ := send(t, photosFront, http.MethodGet, "/logout", http.Header{"Cookie": {strings.Join(jar, "; ")}})
	foundDelete := false
	for _, sc := range resOut.Header.Values("Set-Cookie") {
		if strings.HasPrefix(sc, "acasa_app_photos_session=;") && strings.Contains(sc, "Max-Age=0") {
			foundDelete = true
		}
	}
	if !foundDelete {
		t.Fatalf("expected deletion of sealed cookie name, got %v", resOut.Header.Values("Set-Cookie"))
	}
}

func TestAccountSwitchClearsBrowserStorage(t *testing.T) {
	sealer := NewRandomSealer()
	currentAccount := "ana"
	appHits := 0

	behind := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		appHits++
		_, _ = io.WriteString(w, "app-content")
	}))
	t.Cleanup(behind.Close)

	g := New(Options{
		Authenticate: func(*http.Request, string) (string, error) { return currentAccount, nil },
		Sealer:       sealer,
	})
	_ = g.Set("photos", netip.MustParseAddrPort(behind.Listener.Addr().String()))
	_ = g.Open("photos")

	handler := g.Handler("photos")

	// First browser navigation as Ana (no marker yet) -> serves storage clearing page & sets Ana's marker.
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://acasa.test:8100/", nil)
	req1.TLS = &tls.ConnectionState{}
	req1.Header.Set("Accept", "text/html")
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || !strings.Contains(rec1.Body.String(), "localStorage.clear()") ||
		rec1.Header().Get("Clear-Site-Data") != `"cache", "storage"` || appHits != 0 {
		t.Fatalf("first browser visit did not clear storage: code=%d hits=%d clear=%q", rec1.Code, appHits, rec1.Header().Get("Clear-Site-Data"))
	}
	anaMarker := rec1.Result().Cookies()[0]

	// Reload with Ana's marker -> reaches the app!
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://acasa.test:8100/", nil)
	req2.TLS = &tls.ConnectionState{}
	req2.Header.Set("Accept", "text/html")
	req2.AddCookie(anaMarker)
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || rec2.Body.String() != "app-content" || appHits != 1 {
		t.Fatalf("visit with Ana's marker failed: code=%d body=%q hits=%d", rec2.Code, rec2.Body.String(), appHits)
	}

	// Switch to Ion: background fetch with Ana's marker -> refused 409 + Clear-Site-Data!
	currentAccount = "ion"
	recFetch := httptest.NewRecorder()
	reqFetch := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://acasa.test:8100/api/items", nil)
	reqFetch.TLS = &tls.ConnectionState{}
	reqFetch.Header.Set("Sec-Fetch-Mode", "cors")
	reqFetch.AddCookie(anaMarker)
	handler.ServeHTTP(recFetch, reqFetch)
	if recFetch.Code != http.StatusConflict || !strings.Contains(recFetch.Body.String(), `"account_switched"`) ||
		recFetch.Header().Get("Clear-Site-Data") != `"cache", "storage"` || appHits != 1 {
		t.Fatalf("background fetch during switch got %d %s hits=%d", recFetch.Code, recFetch.Body.String(), appHits)
	}

	// Browser navigation as Ion with Ana's marker -> clears storage, asks to close other tabs, issues Ion's marker!
	recSwitch := httptest.NewRecorder()
	reqSwitch := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://acasa.test:8100/", nil)
	reqSwitch.TLS = &tls.ConnectionState{}
	reqSwitch.Header.Set("Accept", "text/html")
	reqSwitch.AddCookie(anaMarker)
	handler.ServeHTTP(recSwitch, reqSwitch)
	if recSwitch.Code != http.StatusOK || !strings.Contains(recSwitch.Body.String(), "close any other open tabs") || appHits != 1 {
		t.Fatalf("Ion navigation switch failed: code=%d hits=%d", recSwitch.Code, appHits)
	}
	ionMarker := recSwitch.Result().Cookies()[0]

	// Duplicate marker cookies -> refused/cleared (never guesses!).
	recDup := httptest.NewRecorder()
	reqDup := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://acasa.test:8100/api/items", nil)
	reqDup.Header.Set("Sec-Fetch-Mode", "cors")
	reqDup.AddCookie(anaMarker)
	reqDup.AddCookie(ionMarker)
	handler.ServeHTTP(recDup, reqDup)
	if recDup.Code != http.StatusConflict {
		t.Fatalf("duplicate markers got %d, want 409", recDup.Code)
	}

	// Ion with Ion's marker -> reaches the app!
	recIonOK := httptest.NewRecorder()
	reqIonOK := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://acasa.test:8100/", nil)
	reqIonOK.Header.Set("Accept", "text/html")
	reqIonOK.AddCookie(ionMarker)
	handler.ServeHTTP(recIonOK, reqIonOK)
	if recIonOK.Code != http.StatusOK || recIonOK.Body.String() != "app-content" || appHits != 2 {
		t.Fatalf("Ion with own marker failed: code=%d hits=%d", recIonOK.Code, appHits)
	}
}

func TestLoadOrCreateSealKeyPermissionsAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "gateway-seal.key")
	s1, err := LoadOrCreateSealKey(path)
	if err != nil {
		t.Fatalf("first LoadOrCreateSealKey: %v", err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("seal key mode = %o, want 0600 (err=%v)", st.Mode().Perm(), err)
	}
	ct, err := s1.seal("aad", "hello")
	if err != nil {
		t.Fatal(err)
	}
	s2, err := LoadOrCreateSealKey(path)
	if err != nil {
		t.Fatalf("second LoadOrCreateSealKey: %v", err)
	}
	pt, ok := s2.open("aad", ct)
	if !ok || pt != "hello" {
		t.Fatalf("reloaded key failed to decrypt: ok=%v pt=%q", ok, pt)
	}
}
