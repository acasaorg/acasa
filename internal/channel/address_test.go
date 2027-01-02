package channel

import (
	"net/http"
	"testing"
)

func TestOnlyReleasesLookOnGitHub(t *testing.T) {
	got := Built("v0.1.0-beta.1")
	if got.Versions != "https://raw.githubusercontent.com/acasaorg/acasa/refs/heads/releases" ||
		got.Apps != "https://raw.githubusercontent.com/acasaorg/acasa-apps/refs/heads/releases" ||
		got.Archives != "https://github.com/acasaorg/acasa/releases/download" {
		t.Errorf("got %+v", got)
	}
	for _, own := range []string{"", "devel", "v0.0.0-20261224155142-6de31d1a2b3c", "v1.2.3+dirty"} {
		if Built(own).Known() {
			t.Errorf("%q looks for other versions", own)
		}
	}
}

func TestArchivesFollowOnlyHTTPS(t *testing.T) {
	follows := func(to string, before int) bool {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, to, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Referer", "https://example.com")
		ok := onlyHTTPS(req, make([]*http.Request, before)) == nil
		if ok && req.Header.Get("Referer") != "" {
			t.Error("it says where it comes from")
		}
		return ok
	}
	if !follows("https://files.example.com/x", 1) || follows("http://files.example.com/x", 1) || follows("https://files.example.com/x", 4) {
		t.Error("it follows the wrong addresses")
	}
}
