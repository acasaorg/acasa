package hostd

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/catalogue/testsign"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/lists"
)

// What is installed starts without GitHub, but only with the files that it came with.
func TestAnInstalledAppNeedsNoList(t *testing.T) {
	b := newUpdateBench(t)
	b.srv.ConfigureLists(&Lists{Folder: t.TempDir()})
	*b.now = b.now.Add(365 * 24 * time.Hour)
	restart := func() error {
		_, err := b.srv.StopApp(t.Context(), &hostdv1.StopAppRequest{AppId: kuma})
		b.must(err)
		_, err = b.srv.StartApp(t.Context(), &hostdv1.StartAppRequest{AppId: kuma})
		return err
	}
	b.must(restart())

	compose := filepath.Join(releaseFolder(filepath.Join(b.apps, kuma), "2.5.13"), "compose.yaml")
	raw, err := os.ReadFile(compose) //nolint:gosec // a file of this test
	b.must(err)
	b.must(os.WriteFile(compose, append(raw, "# changed\n"...), 0o600))
	b.refused(restart(), "DIGEST_MISMATCH")
	b.must(os.WriteFile(compose, raw, 0o600))
	b.must(restart())

	b.must(os.WriteFile(filepath.Join(b.srv.dir, appChecksumsFile), []byte("{"), 0o600))
	b.refused(restart(), "FAILED")
}

// Older versions are in the list only for restores and for what is installed already.
func TestOnlyTheNewestVersionIsNew(t *testing.T) {
	srv, _, _, now := setupAppServer(t)
	req := uptimeKumaReq(t, srv, 1, "2.5.13", "", *now)
	files := checksumsIn([2][]byte{req.GetManifestJson(), req.GetComposeYaml()})
	entry := func(version string) catalogue.ReleaseEntry {
		return catalogue.ReleaseEntry{Version: version, ManifestSHA256: files.ManifestSHA256, ComposeSHA256: files.ComposeSHA256, RolloutStage: catalogue.StageFull, ReleasedAt: *now}
	}
	list := func(number uint64, versions ...catalogue.ReleaseEntry) {
		t.Helper()
		text, err := testsign.SignIndexJSON(catalogue.Index{
			SchemaVersion: 1, Sequence: number, IssuedAt: *now, ExpiresAt: now.Add(24 * time.Hour),
			Apps: []catalogue.AppIndexEntry{{ID: kuma, Versions: versions}},
		})
		if err != nil {
			t.Fatal(err)
		}
		gives(t, srv, lists.Apps, text)
	}
	list(2, entry("2.5.13"), entry("2.6.0"))
	_, err := srv.InstallApp(t.Context(), req)
	if _, reason := errorReason(err); reason != "NOT_NEWEST" {
		t.Errorf("an old version can be installed: %v", err)
	}
	list(3, entry("2.5.13"))
	if _, err := srv.InstallApp(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	list(4, entry("2.5.13"), entry("2.6.0"))
	if _, err := srv.InstallApp(t.Context(), req); err != nil { // its images are loaded again
		t.Errorf("what is installed can't come back: %v", err)
	}
}
