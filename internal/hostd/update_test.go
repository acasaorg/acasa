package hostd

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/release"
)

func TestDuringAnUpdate(t *testing.T) {
	root := t.TempDir()
	dir, updater := filepath.Join(root, "hostd"), filepath.Join(root, "updater")
	if err := errors.Join(os.Mkdir(dir, 0o700), os.Mkdir(updater, 0o700)); err != nil {
		t.Fatal(err)
	}
	code, err := CreateSetupCode(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := start(t, dir)
	open := release.Journal{ID: rand.Text(), From: "v1.0.0", To: "v1.1.0", Step: release.Switch}
	if err := open.Save(updater); err != nil {
		t.Fatal(err)
	}
	h.want("UPDATE_OPEN", h.claim(code, ana, anaPassword))
	if err := open.Close(updater); err != nil {
		t.Fatal(err)
	}
	h.want("", h.claim(code, ana, anaPassword))

	if err := open.Save(updater); err != nil {
		t.Fatal(err)
	}
	h.want("UPDATE_OPEN", h.confirm("any", withPassword(ana, anaPassword)))
	_, err = h.client.ResetAdmins(t.Context(), &hostdv1.ResetAdminsRequest{})
	h.want("UPDATE_OPEN", err)

	// Damaged is not the same as closed.
	if err := os.WriteFile(filepath.Join(updater, "journal.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.want("FAILED", h.confirm("any", withPassword(ana, anaPassword)))
}

func TestTheEndOfAnUpdateIsRecordedOnce(t *testing.T) {
	root := t.TempDir()
	dir, updater := filepath.Join(root, "hostd"), filepath.Join(root, "updater")
	if err := errors.Join(os.Mkdir(dir, 0o700), os.Mkdir(updater, 0o700)); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateSetupCode(dir); err != nil {
		t.Fatal(err)
	}
	count := func(h *host) (found []*hostdv1.AuditEntry) {
		t.Helper()
		res, err := h.client.ListAuditEntries(t.Context(), &hostdv1.ListAuditEntriesRequest{})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range res.GetEntries() {
			if e.GetAction() == actionUpdate {
				found = append(found, e)
			}
		}
		return found
	}
	h := start(t, dir)
	if got := count(h); len(got) != 0 {
		t.Errorf("without an update: %v", got)
	}
	for i, r := range []release.Result{
		{ID: "one", From: "v1.0.0", To: "v1.1.0", Reason: "it hangs", Time: time.Now()},
		{ID: "two", From: "v1.0.0", To: "v1.1.1", Worked: true, Time: time.Now()},
	} {
		if err := r.Save(updater); err != nil {
			t.Fatal(err)
		}
		count(h) // while it runs
		h = start(t, dir)
		got := count(h)
		if len(got) != i+1 {
			t.Fatalf("after %s: %v", r.ID, got)
		}
		want := map[bool]string{true: "done", false: "failed"}[r.Worked]
		if last := got[i]; last.GetResult() != want || last.GetDetails()["to"] != r.To || last.GetDetails()["reason"] != r.Reason {
			t.Errorf("%s is recorded as %v", r.ID, last)
		}
	}
}

// An update can end before anything stops, and then the next one replaces its
// result. The updater asks for the state of the admins before each.
func TestTwoUpdatesWithoutARestart(t *testing.T) {
	root := t.TempDir()
	dir, updater := filepath.Join(root, "hostd"), filepath.Join(root, "updater")
	if err := errors.Join(os.Mkdir(dir, 0o700), os.Mkdir(updater, 0o700)); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateSetupCode(dir); err != nil {
		t.Fatal(err)
	}
	h := start(t, dir)
	for _, id := range []string{"one", "two"} {
		if _, err := h.client.GetStatus(t.Context(), &hostdv1.GetStatusRequest{}); err != nil {
			t.Fatal(err)
		}
		if err := (release.Result{ID: id, From: "v1.0.0", To: "v1.1.0", Reason: "the updater doesn't work"}).Save(updater); err != nil {
			t.Fatal(err)
		}
	}
	res, err := h.client.ListAuditEntries(t.Context(), &hostdv1.ListAuditEntriesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, e := range res.GetEntries() {
		if e.GetAction() == actionUpdate {
			found = append(found, e.GetDetails()["update"])
		}
	}
	if len(found) != 2 {
		t.Errorf("the audit log has only %v", found)
	}
}
