package installer

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acasaorg/acasa/internal/release"
)

// downloaded is a server with v1.0.0, and an archive that acasa-hostd has checked.
func downloaded(t *testing.T, version string) (archive string) {
	t.Helper()
	old := at
	t.Cleanup(func() { at = old })
	at = release.At(t.TempDir())
	archive = release.Archive(at.Hostd, version)
	if err := errors.Join(os.MkdirAll(filepath.Dir(archive), 0o700), os.MkdirAll(at.Updater, 0o700), os.MkdirAll(at.Releases, 0o700), os.MkdirAll(at.Core, 0o700),
		os.WriteFile(archive, []byte("archive"), 0o600), at.SaveState(release.State{Version: "v1.0.0", Finished: true})); err != nil {
		t.Fatal(err)
	}
	return archive
}

func isThere(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestAnEarlyEndIsWrittenDown(t *testing.T) {
	archive := downloaded(t, "v1.1.0")
	if err := endEarly("v1.1.0", errors.New("no space")); err != nil {
		t.Fatal(err)
	}
	r, err := release.LastUpdate(at.Updater)
	if err != nil || r == nil {
		t.Fatal(r, err)
	}
	if r.ID == "" || r.From != "v1.0.0" || r.To != "v1.1.0" || r.Worked || r.Reason != "no space" || r.Time.IsZero() {
		t.Errorf("got %+v", r)
	}
	if isThere(archive) {
		t.Error("the archive stays")
	}
}

// That one has its own end, and must not get this one.
func TestAnEarlyEndDuringAnotherUpdate(t *testing.T) {
	downloaded(t, "v1.1.0")
	if err := (release.Journal{ID: "other", From: "v1.0.0", To: "v1.1.0", Step: release.Asked}).Save(at.Updater); err != nil {
		t.Fatal(err)
	}
	if err := endEarly("v1.1.0", errors.New("another update")); err != nil {
		t.Fatal(err)
	}
	if r, err := release.LastUpdate(at.Updater); err != nil || r != nil {
		t.Errorf("got %+v, %v", r, err)
	}
}

// Only what is inside says which version an archive holds.
func TestAnotherVersionInTheArchive(t *testing.T) {
	archive := downloaded(t, "v1.2.0")
	pack(t, archive, "v1.1.0")
	started, err := replace(t.Context(), "v1.0.0", archive, "v1.2.0", sayTo(io.Discard))
	if started || err == nil || !strings.Contains(err.Error(), "it should be v1.2.0") {
		t.Errorf("started: %v, %v", started, err)
	}
	if left, err := os.ReadDir(at.Releases); err != nil || len(left) > 0 || isThere(archive) {
		t.Errorf("%v stay, %v", left, err)
	}
}

// pack makes a release that is good enough for unpacking.
func pack(t *testing.T, path, version string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self) //nolint:gosec // a real program for this processor
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path) //nolint:gosec // in the folder of the test
	if err != nil {
		t.Fatal(err)
	}
	zip, err := gzip.NewWriterLevel(f, gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	w := tar.NewWriter(zip)
	add := func(name string, content []byte) {
		err := w.WriteHeader(&tar.Header{Name: "acasa/" + name, Mode: 0o755, Size: int64(len(content))})
		if _, writeErr := w.Write(content); err != nil || writeErr != nil {
			t.Fatal(err, writeErr)
		}
	}
	for _, name := range []string{"acasa", "acasa-hostd", "acasa-updater", "acasad"} {
		add("bin/"+name, program)
	}
	for _, name := range []string{"acasad.service", "acasad.socket", "acasa-hostd.service", release.UpdateUnit, release.RecoverUnit} {
		add("units/"+name, []byte("# Managed by acasa.\n"))
	}
	add("version", []byte(version+"\n"))
	if err := errors.Join(w.Close(), zip.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
}
