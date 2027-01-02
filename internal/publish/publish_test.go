package publish

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/channel"
)

var now = time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

func open(t *testing.T, folder, name string, seen uint64) *channel.List {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(folder, name, "release.json")) //nolint:gosec // in a test
	if err != nil {
		t.Fatal(err)
	}
	l, err := channel.Open(text, name, seen, now)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestVersions(t *testing.T) {
	folder, files := t.TempDir(), t.TempDir()
	one := func(version string) channel.Release {
		t.Helper()
		if err := os.WriteFile(filepath.Join(files, channel.ArchiveName(version, "amd64")), []byte("an archive"), 0o600); err != nil {
			t.Fatal(err)
		}
		archives, err := Archives(files, version)
		if err != nil {
			t.Fatal(err)
		}
		return channel.Release{Version: version, Date: now, Archives: archives, News: map[string]string{"en": "Apps & more."}}
	}
	for _, version := range []string{"v0.1.0-beta.1", "v0.1.0-beta.2"} {
		if err := Version(folder, one(version)); err != nil {
			t.Fatal(err)
		}
	}
	beta := open(t, folder, "beta", 2)
	if next := beta.Next("v0.1.0-beta.1", "amd64", channel.AtOnce); next == nil || next.Version != "v0.1.0-beta.2" {
		t.Errorf("beta.1 is offered %+v", next)
	}
	if beta.Next("v0.1.0-beta.1", "arm64", channel.AtOnce) != nil {
		t.Error("arm64 is offered a version that it has no archive of")
	}
	for _, wrong := range []string{"v0.1.0-beta.2", "v0.1.0-beta.1", "devel", "v0.2.0+dirty", "v0.0.0-20261224155142-6de31d1a2b3c"} {
		r := one("v0.3.0")
		r.Version = wrong
		if Version(folder, r) == nil {
			t.Errorf("%s was published", wrong)
		}
	}
	if err := Withdraw(folder, "v0.1.0-beta.2", now); err != nil {
		t.Fatal(err)
	}
	if beta = open(t, folder, "beta", 3); beta.Next("v0.1.0-beta.1", "amd64", channel.AtOnce) != nil {
		t.Error("a withdrawn version is offered")
	}
	if Withdraw(folder, "v0.1.0-beta.2", now) == nil || Withdraw(folder, "v0.1.0-beta.9", now) == nil {
		t.Error("it withdrew a version that it can't")
	}
	if err := Version(folder, one("v0.1.0")); err != nil {
		t.Fatal(err)
	}
	open(t, folder, "stable", 1)
	if next := open(t, folder, "beta", 4).Next("v0.1.0-beta.2", "amd64", channel.AtOnce); next == nil || next.Version != "v0.1.0" {
		t.Errorf("the end of the beta is offered as %+v", next)
	}
}

func TestNewsNeedsEnglish(t *testing.T) {
	folder := t.TempDir()
	put := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(folder, name), []byte("Text.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("ro.txt")
	if _, err := News(folder); err == nil {
		t.Error("it is complete without English")
	}
	put("en.txt")
	if news, err := News(folder); err != nil || len(news) != 2 || news["ro"] != "Text." {
		t.Errorf("got %v, %v", news, err)
	}
}

func TestApps(t *testing.T) {
	folder := t.TempDir()
	bundle, err := catalogue.LoadStarterBundle()
	if err != nil {
		t.Fatal(err)
	}
	kuma := slices.IndexFunc(bundle.Apps, func(a catalogue.StoreApp) bool { return a.App.ID == "uptime-kuma" })
	app := &bundle.Apps[kuma]
	ids := []string{"uptime-kuma"}
	read := func(name string) []byte {
		t.Helper()
		text, err := os.ReadFile(filepath.Join(folder, name)) //nolint:gosec // in a test
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	if err := Apps(folder, bundle, ids, now); err != nil {
		t.Fatal(err)
	}
	first := app.App.Version
	if Apps(folder, bundle, ids, now) == nil || Apps(folder, bundle, []string{"unknown"}, now) == nil {
		t.Error("it published nothing as something new")
	}
	compose := app.ComposeYAML
	app.ComposeYAML += "\n# changed\n"
	if err := Apps(folder, bundle, ids, now); err == nil || !strings.Contains(err.Error(), "new version") {
		t.Errorf("a version got other files: %v", err)
	}
	if string(read("uptime-kuma/"+first+"/compose.yaml")) != compose {
		t.Error("the file of a version that is out has changed")
	}
	app.App.Version = "99.0.0"
	if err := Apps(folder, bundle, ids, now); err != nil {
		t.Fatal(err)
	}
	index, err := catalogue.ReadIndex(read("index.json"), 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{first, "99.0.0"} {
		to := "uptime-kuma/" + version + "/"
		if _, _, err := index.VerifyReleasePayloads("uptime-kuma", version, read(to+"manifest.json"), read(to+"compose.yaml")); err != nil {
			t.Errorf("%s: %v", version, err)
		}
	}
}
