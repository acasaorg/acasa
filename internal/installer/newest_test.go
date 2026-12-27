package installer

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/channel/testsign"
	"github.com/acasaorg/acasa/internal/release"
)

func TestTheNewestVersion(t *testing.T) {
	defer func(old release.Paths) { at = old }(at)
	at = release.At(t.TempDir())
	for _, folder := range []string{at.Hostd, at.Updater, at.Core, at.Releases} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	content := []byte(strings.Repeat("acasa ", 100_000))
	sum := sha256.Sum256(content)
	now := time.Now()
	list := func(number uint64) []byte {
		return testsign.File(1, channel.List{
			Number: number, Channel: "stable", Made: now, Ends: now.Add(time.Hour),
			Releases: []channel.Release{{
				Version:  "v1.1.0",
				Archives: map[string]channel.Archive{channel.Processor: {Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:])}},
				News:     map[string]string{"en": "New."},
			}},
		})
	}
	file, sent := list(5), content
	var meanwhile func()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "release.json") {
			if meanwhile != nil {
				meanwhile()
			}
			_, _ = w.Write(file)
			return
		}
		http.ServeContent(w, r, "", now, strings.NewReader(string(sent)))
	}))
	defer site.Close()
	source := channel.Source{Site: site.URL, Key: testsign.Offline().Public().(ed25519.PublicKey)}

	if _, err := newest(t.Context(), channel.Source{}, "v1.0.0"); err == nil {
		t.Error("it looks without a key")
	}
	if r, err := newest(t.Context(), source, "v1.1.0"); err != nil || r != nil {
		t.Errorf("nothing is newer: %v, %v", r, err)
	}
	r, err := newest(t.Context(), source, "v1.0.0")
	if err != nil || r == nil || r.Version != "v1.1.0" {
		t.Fatalf("got %v, %v", r, err)
	}
	file = list(4)
	if _, err := newest(t.Context(), source, "v1.0.0"); !errors.Is(err, channel.ErrOld) {
		t.Errorf("an older list: %v", err)
	}

	// acasa-hostd sees a newer list while this one arrives.
	file = list(6)
	seenFile := filepath.Join(at.Hostd, channel.SeenFile)
	meanwhile = func() {
		if err := (channel.Seen{Key: 1, List: 7}).Save(seenFile); err != nil {
			t.Error(err)
		}
	}
	if _, err := newest(t.Context(), source, "v1.0.0"); !errors.Is(err, channel.ErrOld) {
		t.Errorf("another program saw a newer list: %v", err)
	}
	if seen, err := channel.LoadSeen(seenFile); err != nil || seen.List != 7 {
		t.Errorf("the numbers went back: %v, %v", seen, err)
	}

	// A part is here from before, and one of another version.
	part := filepath.Join(at.Updater, "download-"+hex.EncodeToString(sum[:]))
	other := filepath.Join(at.Updater, "download-other")
	if err := errors.Join(os.WriteFile(part, content[:1000], 0o600), os.WriteFile(other, content, 0o600)); err != nil {
		t.Fatal(err)
	}
	var said strings.Builder
	path, err := download(t.Context(), source, r, sayTo(&said))
	if err != nil {
		t.Fatal(err)
	}
	if text, err := os.ReadFile(path); err != nil || string(text) != string(content) || !strings.Contains(said.String(), "Downloading acasa v1.1.0") {
		t.Errorf("%d bytes, %v, said %q", len(text), err, said.String())
	}
	if _, err := os.Stat(other); err == nil {
		t.Error("the other part stays")
	}

	sent = []byte(strings.Repeat("ACASA ", 100_000))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := download(t.Context(), source, r, sayTo(&said)); err == nil {
		t.Error("it takes another archive")
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the wrong archive stays")
	}
}

// Otherwise a website that sends a byte now and then would keep the lock, and
// nobody could update or remove acasa.
func TestADownloadThatTakesTooLong(t *testing.T) {
	downloaded(t, "v1.1.0")
	defer func(old time.Duration) { longestDownload = old }(longestDownload)
	longestDownload = 300 * time.Millisecond
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for r.Context().Err() == nil {
			_, _ = w.Write([]byte("a"))
			_ = http.NewResponseController(w).Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}))
	defer site.Close()
	sum := strings.Repeat("a", 64)
	r := &channel.Release{Version: "v1.1.0", Archives: map[string]channel.Archive{channel.Processor: {Size: 1000, SHA256: sum}}}
	ended := make(chan error, 1)
	go func() {
		_, err := download(t.Context(), channel.Source{Site: site.URL}, r, sayTo(io.Discard))
		ended <- err
	}()
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(err.Error(), "took too long") {
			t.Errorf("got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it goes on")
	}
	if info, err := os.Stat(filepath.Join(at.Updater, "download-"+sum)); err != nil || info.Size() == 0 {
		t.Errorf("what has arrived is gone: %v", err)
	}
}
