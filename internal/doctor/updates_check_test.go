package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/release"
)

func TestCheckUpdatesJournalAndResult(t *testing.T) {
	t.Parallel()

	// 1. Fresh server with no updater journal or result -> ok/none.
	cfg := Config{DataDir: t.TempDir()}
	c := checkUpdates(cfg)
	if c.Status != StatusOK || c.Code != "none" || c.Details["open_update"] != "false" {
		t.Fatalf("no update files got %+v, want ok/none", c)
	}

	updaterDir := filepath.Join(cfg.DataDir, "updater")
	if err := os.MkdirAll(updaterDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// 2. Successful last update -> ok/ok.
	okRes := release.Result{ID: "u1", From: "v1.0.0", To: "v1.1.0", Worked: true, Time: time.Now().UTC()}
	if err := okRes.Save(updaterDir); err != nil {
		t.Fatal(err)
	}
	c = checkUpdates(cfg)
	if c.Status != StatusOK || c.Code != "ok" || c.Details["last_worked"] != "true" || c.Details["to"] != "v1.1.0" {
		t.Fatalf("successful update got %+v, want ok/ok", c)
	}

	// 3. Rolled-back last update -> warn/last_update_failed (and diag omits free-form reason).
	failRes := release.Result{
		ID:     "u2",
		From:   "v1.1.0",
		To:     "v1.2.0",
		Worked: false,
		Reason: "secret-path /home/vlad/private failed",
		Time:   time.Now().UTC(),
	}
	if err := failRes.Save(updaterDir); err != nil {
		t.Fatal(err)
	}
	c = checkUpdates(cfg)
	if c.Status != StatusWarn || c.Code != "last_update_failed" || c.Details["last_worked"] != "false" {
		t.Fatalf("failed update got %+v, want warn/last_update_failed", c)
	}
	diag := summarizeReport(Report{Checks: []Check{c}})
	if len(diag.Checks) != 1 || diag.Checks[0].Details["to"] != "v1.2.0" {
		t.Fatalf("diag summary wrong: %+v", diag.Checks)
	}
	for k, v := range diag.Checks[0].Details {
		if strings.Contains(v, "secret-path") || strings.Contains(v, "/home/vlad") {
			t.Fatalf("diag updates leaked %s=%s", k, v)
		}
	}

	// 4. Open update journal takes precedence over last result -> warn/update_open.
	j := release.Journal{ID: "u3", From: "v1.1.0", To: "v1.3.0", Step: release.Switch, Reason: "secret-reason"}
	if err := j.Save(updaterDir); err != nil {
		t.Fatal(err)
	}
	c = checkUpdates(cfg)
	if c.Status != StatusWarn || c.Code != "update_open" || c.Details["step"] != "switch" || c.Details["to"] != "v1.3.0" {
		t.Fatalf("open journal got %+v, want warn/update_open", c)
	}

	// 5. Damaged journal (invalid JSON or bad versions/step) -> fail/journal_damaged.
	if err := os.WriteFile(filepath.Join(updaterDir, "journal.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	c = checkUpdates(cfg)
	if c.Status != StatusFail || c.Code != "journal_damaged" {
		t.Fatalf("damaged journal got %+v, want fail/journal_damaged", c)
	}

	// 6. Symlink journal is refused -> fail/journal_damaged.
	if err := os.Remove(filepath.Join(updaterDir, "journal.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(updaterDir, "result.json"), filepath.Join(updaterDir, "journal.json")); err != nil {
		t.Fatal(err)
	}
	c = checkUpdates(cfg)
	if c.Status != StatusFail || c.Code != "journal_damaged" {
		t.Fatalf("symlink journal got %+v, want fail/journal_damaged", c)
	}

	// 7. Damaged result file -> warn/result_damaged.
	if err := os.Remove(filepath.Join(updaterDir, "journal.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(updaterDir, "result.json"), []byte(`{"from":"bad","to":"v1.2.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c = checkUpdates(cfg)
	if c.Status != StatusWarn || c.Code != "result_damaged" {
		t.Fatalf("damaged result got %+v, want warn/result_damaged", c)
	}

	// 8. Unreadable updater dir (non-root) -> unknown/permission_denied.
	if os.Geteuid() != 0 {
		noAccess := filepath.Join(t.TempDir(), "updater")
		if err := os.MkdirAll(noAccess, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(noAccess, 0o700) })
		c = checkUpdates(Config{DataDir: filepath.Dir(noAccess)})
		if c.Status != StatusUnknown || c.Code != "permission_denied" {
			t.Fatalf("permission denied got %+v, want unknown/permission_denied", c)
		}
	}
}

func TestCheckUpdatesWhenNothingLooks(t *testing.T) {
	t.Parallel()
	cfg := Config{DataDir: t.TempDir(), ListsDir: t.TempDir()}
	dir := filepath.Join(cfg.DataDir, "hostd")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "look-for-lists")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := checkUpdates(cfg); got.Code != "none" {
		t.Errorf("it has only just asked: %+v", got)
	}
	at := time.Now().Add(-11 * time.Minute)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	if got := checkUpdates(cfg); got.Code != "lists_stuck" {
		t.Errorf("got %+v", got)
	}
}

func TestCheckUpdatesWithoutGitHub(t *testing.T) {
	t.Parallel()
	folder, now := t.TempDir(), time.Now()
	cfg := Config{DataDir: t.TempDir(), ListsDir: folder}
	for _, c := range []struct {
		days int
		want string
	}{{6, "none"}, {7, "list_old"}} {
		for file, age := range map[string]int{"release.json": c.days, "looked": 0} {
			at := now.AddDate(0, 0, -age)
			path := filepath.Join(folder, file)
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
		}
		if got := checkUpdates(cfg); got.Code != c.want {
			t.Errorf("after %d days: got %+v, want %s", c.days, got, c.want)
		}
	}
}
