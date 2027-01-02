package hostd

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/backup/report"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

func TestBackupStatus(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 10, 8, 0, 0, 0, time.UTC)
	up := 100 * time.Hour
	s := &Server{dir: t.TempDir(), now: func() time.Time { return now }, uptime: func() time.Duration { return up }}
	status := func() *hostdv1.GetBackupStatusResponse {
		t.Helper()
		got, err := s.GetBackupStatus(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	save := func(r report.Report) {
		t.Helper()
		if err := report.Save(s.dir, r); err != nil {
			t.Fatal(err)
		}
	}
	if got := status(); got.GetSetUp() {
		t.Errorf("without a folder: %v", got)
	}
	save(report.Report{SetUp: now.Add(-time.Hour)})
	if got := status(); !got.GetSetUp() || got.GetLate() || got.GetLastGood() != nil {
		t.Errorf("just set up: %v", got)
	}
	r := report.Report{SetUp: now.Add(-900 * time.Hour), Good: 7, LastGood: now.Add(-5 * time.Hour)}
	save(r)
	if got := status(); got.GetGood() != 7 || got.GetLate() || got.GetProblem() != "" || !got.GetLastGood().AsTime().Equal(r.LastGood) {
		t.Errorf("a good one tonight: %v", got)
	}
	r.Problem, r.MissingApps = report.Apps, []string{"photos"}
	save(r)
	if got := status(); got.GetProblem() != "apps" || got.GetLate() || len(got.GetMissingApps()) != 1 {
		t.Errorf("without an app: %v", got)
	}
	r.LastGood, r.Problem, r.MissingApps = now.Add(-49*time.Hour), report.Missing, nil
	save(r)
	if got := status(); !got.GetLate() || got.GetProblem() != "missing" {
		t.Errorf("none for two days: %v", got)
	}
	// The server was off on holiday, and has just started.
	up = 10 * time.Minute
	if got := status(); got.GetLate() {
		t.Errorf("after the start: %v", got)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "backup-status.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := status(); !got.GetSetUp() || got.GetProblem() != "other" {
		t.Errorf("a damaged report: %v", got)
	}
}
