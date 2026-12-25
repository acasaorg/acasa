package accounts

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func forgotten(t *testing.T, host, path string) []string {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	r.Host = host
	r.Header.Set("Cookie", PlainCookie+"=acasa_a; "+PlainCookie+"=acasa_b")
	h := http.Header{}
	ForgetAdded(h, r)
	return h["Set-Cookie"]
}

func TestForgettingStaysSmall(t *testing.T) {
	long := "/api/" + strings.Repeat("a", 900_000)
	for _, address := range []struct{ host, path string }{
		{"a.b.c.d.e.f.g.h.i.j.k", long + "/b/c/d/e/f"},
		{"a.b.c.d.e.f.g.h.i.j.k", strings.Repeat("/a", 400_000)},
		{strings.Repeat("a.", 400_000) + "b", "/api/v1/session"},
		{strings.Repeat("a", 900_000) + ".b", "/api/v1/session"},
	} {
		size := 0
		for _, line := range forgotten(t, address.host, address.path) {
			size += len(line)
		}
		if size > 20_000 {
			t.Errorf("%.20s%.20s: %d bytes", address.host, address.path, size)
		}
	}
}

// The real cookie has Path=/ and no Domain.
func TestForgettingKeepsTheRealCookie(t *testing.T) {
	for _, host := range []string{
		"acasa", "acasa.local", "my_server.localhost", "192.168.1.5", "[fd00::1]:80", "a;b.local", "a b.local", "ä.local", ".local", "acasa.local.", "github.io", "",
	} {
		for _, path := range []string{"/", "//", "/;/x", "/%3B/x", "/api/v1/session", "/a%20b/", "/ä/x"} {
			for _, line := range forgotten(t, host, "http://x"+path) {
				browser := strings.Split(line, ";") // as a browser reads it
				where := map[string]string{}
				for _, part := range browser[1:] {
					key, value, _ := strings.Cut(strings.TrimSpace(part), "=")
					where[key] = value
				}
				named := strings.HasPrefix(browser[0], PlainCookie+"=")
				if named && (where["Domain"] == "" && where["Path"] == "/" || !strings.HasPrefix(where["Path"], "/")) {
					t.Errorf("%q %q: %s", host, path, line)
				}
			}
		}
	}
	for host, want := range map[string]string{
		"my_server.localhost:8080": "acasa_session=; Path=/; Domain=my_server.localhost; Max-Age=0",
		"acasa.home.example":       "acasa_session=; Path=/; Domain=home.example; Max-Age=0",
	} {
		if got := forgotten(t, host, "/api"); !slices.Contains(got, want) {
			t.Errorf("%s misses %s: %q", host, want, got)
		}
	}
}

// An app can have folders as deep as this one, and each can have an added cookie.
func TestForgettingInADeepFolder(t *testing.T) {
	const deep = "/index.php/apps/files/ana/photos/2025/summer/sea"
	got := forgotten(t, "cloud.home.example", deep+"/one.jpg")
	for path := deep; path != ""; path = path[:strings.LastIndex(path, "/")] {
		for _, want := range []string{path, path + "/"} {
			if !slices.Contains(got, "acasa_session=; Path="+want+"; Max-Age=0") {
				t.Errorf("a cookie for %s stays", want)
			}
		}
	}
}
