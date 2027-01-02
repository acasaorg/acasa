package lists

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/channel"
)

func TestFetch(t *testing.T) {
	site := map[string]string{"/beta/release.json": "versions", "/apps/index.json": "apps"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		text, ok := site[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(text))
	}))
	defer server.Close()
	from, folder := channel.At(server.URL), t.TempDir()
	want := func(l List, want string) time.Time {
		t.Helper()
		got, loaded, err := l.Read(folder)
		if err != nil || string(got) != want {
			t.Errorf("got %q %v, want %q", got, err, want)
		}
		return loaded
	}
	if err := Fetch(t.Context(), from, "beta", folder); err != nil {
		t.Fatal(err)
	}
	want(Versions, "versions")
	if loaded := want(Apps, "apps"); time.Since(loaded) > time.Minute {
		t.Errorf("loaded at %s", loaded)
	}

	// Half of it works: the other one stays as it was, also its age.
	long := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	for _, l := range []List{Versions, Apps} {
		if err := os.Chtimes(filepath.Join(folder, l.file), long, long); err != nil {
			t.Fatal(err)
		}
	}
	site["/apps/index.json"] = "newer apps"
	for _, bad := range []string{"", string(bytes.Repeat([]byte("x"), channel.MaxFile+1))} {
		site["/beta/release.json"] = bad
		if err := Fetch(t.Context(), from, "beta", folder); err == nil {
			t.Errorf("a list with %d bytes is accepted", len(bad))
		}
	}
	delete(site, "/beta/release.json")
	if err := Fetch(t.Context(), from, "beta", folder); err == nil {
		t.Error("a missing list is no error")
	}
	if loaded := want(Versions, "versions"); !loaded.Equal(long) {
		t.Errorf("the old list counts as loaded at %s", loaded)
	}
	if loaded := want(Apps, "newer apps"); time.Since(loaded) > time.Minute {
		t.Errorf("loaded at %s", loaded)
	}
}

func TestGitHubIsAskedTooOften(t *testing.T) {
	asked, answer := 0, http.StatusTooManyRequests
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		w.WriteHeader(answer)
	}))
	defer server.Close()
	folder := t.TempDir()
	if err := Fetch(t.Context(), channel.At(server.URL), "beta", folder); err == nil || !Refused(folder) || asked != 1 {
		t.Errorf("got %v after %d questions", err, asked)
	}
	answer = http.StatusInternalServerError
	if err := Fetch(t.Context(), channel.At(server.URL), "beta", folder); err == nil || Refused(folder) || asked != 3 {
		t.Errorf("got %v after %d questions", err, asked)
	}
}

func TestReadRefusesTricks(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, put := range map[string]func(path string) error{
		"nothing":   func(string) error { return nil },
		"link":      func(path string) error { return os.Symlink(secret, path) },
		"pipe":      func(path string) error { return unix.Mkfifo(path, 0o600) },
		"folder":    func(path string) error { return os.Mkdir(path, 0o700) },
		"empty":     func(path string) error { return os.WriteFile(path, nil, 0o600) },
		"too large": func(path string) error { return os.WriteFile(path, make([]byte, Versions.most+1), 0o600) },
	} {
		folder := t.TempDir()
		if err := put(filepath.Join(folder, Versions.file)); err != nil {
			t.Fatal(err)
		}
		if text, _, err := Versions.Read(folder); err == nil {
			t.Errorf("%s: got %q", name, text)
		}
	}
}
