package hostd

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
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

// A damaged journal stops the updater, so nothing can bring the old admins back by
// itself. While the updater runs, it still can: it read the journal before.
func TestAResetWithADamagedJournal(t *testing.T) {
	for name, text := range map[string]string{"empty": "", "half": `{"id":"x"`, "no versions": `{"id":"x","step":"switch"}`} {
		t.Run(name, func(t *testing.T) {
			h := claimed(t)
			updater := filepath.Join(filepath.Dir(h.dir), "updater")
			if err := errors.Join(os.MkdirAll(updater, 0o700), os.WriteFile(filepath.Join(updater, "journal.json"), []byte(text), 0o600)); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Remove(filepath.Join(updater, "journal.json")) })
			h.server.updateLock = filepath.Join(t.TempDir(), "lock")

			unlock, free, err := release.Lock(h.server.updateLock)
			if err != nil || !free {
				t.Fatal(free, err)
			}
			_, err = h.client.ResetAdmins(t.Context(), &hostdv1.ResetAdminsRequest{})
			h.want("UPDATE_OPEN", err)
			h.wantState(hostdv1.SetupState_SETUP_STATE_DONE)
			unlock()

			res, err := h.client.ResetAdmins(t.Context(), &hostdv1.ResetAdminsRequest{})
			h.want("", err)
			if !res.GetUpdateJournalDamaged() || res.GetAuditIncomplete() {
				t.Errorf("the answer is %v", res)
			}
			h.want("", h.claim(res.GetSetupCode(), ion, ionPassword))
			h.want("FAILED", h.confirm("any", withPassword(ion, ionPassword))) // everything else waits
		})
	}
}

// acasa-updater uses release.At("/") too. A lock somewhere else would never be held,
// so the reset would run in the middle of an update with a damaged journal.
func TestTheLockIsTheOneOfTheUpdater(t *testing.T) {
	s := New(t.TempDir(), "v1.0.0", nil, nil)
	if want := release.At("/").Lock; s.updateLock != want || want != "/run/acasa-updater.lock" {
		t.Errorf("acasa-hostd looks at %q, the updater holds %q", s.updateLock, want)
	}
}

// The updater changes nothing with such a journal, so waiting doesn't help.
func TestNoResetWithAnUnknownStep(t *testing.T) {
	for _, step := range []release.Step{"", "later"} {
		h := claimed(t)
		updater := filepath.Join(filepath.Dir(h.dir), "updater")
		if err := os.MkdirAll(updater, 0o700); err != nil {
			t.Fatal(err)
		}
		j := release.Journal{ID: "x", From: "v1.0.0", To: "v1.1.0", Step: step}
		if err := j.Save(updater); err != nil {
			t.Fatal(err)
		}
		_, err := h.client.ResetAdmins(t.Context(), &hostdv1.ResetAdminsRequest{})
		h.want("UPDATE_OPEN", err)
		if err == nil || !strings.Contains(err.Error(), release.JournalPath(updater)) || !strings.Contains(err.Error(), "acasa-recover") {
			t.Errorf("step %q: the message doesn't help: %v", step, err)
		}
		h.wantState(hostdv1.SetupState_SETUP_STATE_DONE)
		if err := j.Close(updater); err != nil {
			t.Fatal(err)
		}
	}
}

// It may be readable again later, and then the updater goes back.
func TestNoResetWithAJournalThatCannotBeRead(t *testing.T) {
	h := claimed(t)
	journal := filepath.Join(filepath.Dir(h.dir), "updater", "journal.json")
	if err := os.MkdirAll(journal, 0o700); err != nil {
		t.Fatal(err)
	}
	h.server.updateLock = filepath.Join(t.TempDir(), "lock")
	_, err := h.client.ResetAdmins(t.Context(), &hostdv1.ResetAdminsRequest{})
	h.want("FAILED", err)
	if err == nil || !strings.Contains(err.Error(), journal) || !strings.Contains(err.Error(), "acasa-recover") {
		t.Errorf("the message doesn't help: %v", err)
	}
	h.wantState(hostdv1.SetupState_SETUP_STATE_DONE)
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

// While the disk is full, the end of an update can't be written. Pages of a long
// log must stay quick meanwhile, and the entry follows later.
func TestTheEndOfAnUpdateOnAFullDisk(t *testing.T) {
	root := t.TempDir()
	dir, updater := filepath.Join(root, "hostd"), filepath.Join(root, "updater")
	if err := errors.Join(os.Mkdir(dir, 0o700), os.Mkdir(updater, 0o700)); err != nil {
		t.Fatal(err)
	}
	line := `{"number":%d,"version":"1.0.0","action":"test","result":"done"}` + "\n"
	var text strings.Builder
	for i := range 100_000 {
		fmt.Fprintf(&text, line, i+1)
	}
	file := filepath.Join(dir, auditFile)
	if err := os.WriteFile(file, []byte(text.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	h := start(t, dir)
	works := h.server.audit.file // it has one more entry, about missing credentials
	full, err := os.Open(file)   // can't be written
	if err != nil {
		t.Fatal(err)
	}
	h.server.audit.file = full
	if err := (release.Result{ID: "one", From: "v1.0.0", To: "v1.1.0", Worked: true, Time: time.Now()}).Save(updater); err != nil {
		t.Fatal(err)
	}
	newest := func() *hostdv1.AuditEntry {
		t.Helper()
		res, err := h.client.ListAuditEntries(t.Context(), &hostdv1.ListAuditEntriesRequest{Before: math.MaxInt64, Limit: 1})
		if err != nil || len(res.GetEntries()) != 1 {
			t.Fatalf("got %v, %v", res, err)
		}
		return res.GetEntries()[0]
	}
	newest()
	began := time.Now()
	for range 50 {
		newest()
	}
	if took := time.Since(began); took > 3*time.Second { // reading all of it each time takes at least 9
		t.Errorf("50 pages took %v", took)
	}
	h.server.audit.file = works
	if e := newest(); e.GetAction() != actionUpdate || e.GetNumber() != 100_002 {
		t.Errorf("the update is missing: %v", e)
	}
	if e := newest(); e.GetNumber() != 100_002 {
		t.Errorf("the update is there twice: %v", e)
	}
}

// When only the flush fails, the line is written. Then the log must not get the
// same update again with each page.
func TestTheEndOfAnUpdateWithoutAFlush(t *testing.T) {
	root := t.TempDir()
	dir, updater := filepath.Join(root, "hostd"), filepath.Join(root, "updater")
	if err := errors.Join(os.Mkdir(dir, 0o700), os.Mkdir(updater, 0o700)); err != nil {
		t.Fatal(err)
	}
	h := start(t, dir)
	if err := (release.Result{ID: "one", From: "v1.0.0", To: "v1.1.0", Worked: true, Time: time.Now()}).Save(updater); err != nil {
		t.Fatal(err)
	}
	written, pipe, err := os.Pipe() // a pipe takes what is written, but can't be flushed
	if err != nil {
		t.Fatal(err)
	}
	if pipe.Sync() == nil {
		t.Fatal("this flush should fail")
	}
	h.server.audit.file = pipe
	for range 10 {
		h.server.noteUpdate()
	}
	if err := pipe.Close(); err != nil {
		t.Fatal(err)
	}
	lines, err := io.ReadAll(written)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(lines), actionUpdate); n != 1 {
		t.Errorf("the update was written %d times", n)
	}
}

func TestTheEndOfARestore(t *testing.T) {
	h := claimed(t)
	updater := filepath.Join(filepath.Dir(h.dir), "updater")
	for _, r := range []release.Result{
		{ID: "one", From: "v1.0.0", To: "v1.0.0", Worked: true, Restored: true, Time: time.Now()},
		{ID: "two", From: "v1.0.0", To: "v1.0.0", Reason: "it was interrupted", Restored: true, Time: time.Now()},
	} {
		if err := errors.Join(os.MkdirAll(updater, 0o700), r.Save(updater)); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := h.client.GetStatus(t.Context(), &hostdv1.GetStatusRequest{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	text, err := os.ReadFile(filepath.Join(h.dir, auditFile))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(text), actionRestore); got != 2 || strings.Contains(string(text), actionUpdate) || !strings.Contains(string(text), "it was interrupted") {
		t.Errorf("%d entries in %s", got, text)
	}
}
