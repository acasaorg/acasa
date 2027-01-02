package doctor

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/backup/report"
)

func TestBackupsCheck(t *testing.T) {
	t.Parallel()
	hostd := filepath.Join(t.TempDir(), "hostd")
	mustMkdir(t, hostd, 0o700)
	cfg := Config{HostSocket: startTestHostd(t, hostd, "1.0.0")}
	check := func(code, status string) {
		t.Helper()
		got := findCheck(t, RunChecks(t.Context(), cfg, "backups"), "backups")
		if got.Code != code || got.Status != status {
			t.Errorf("got %+v, want %s", got, code)
		}
	}
	check("not_set_up", StatusOK)
	r := report.Report{SetUp: time.Now(), LastGood: time.Now(), Good: 1}
	for _, c := range []struct {
		problem      report.Problem
		code, status string
	}{{"", "ok", StatusOK}, {report.Full, "backup_failed", StatusWarn}, {report.Apps, "backup_without_apps", StatusWarn}} {
		r.Problem = c.problem
		if err := report.Save(hostd, r); err != nil {
			t.Fatal(err)
		}
		check(c.code, c.status)
	}
	cfg.HostSocket += "-gone"
	check("unreachable", StatusUnknown)
}
