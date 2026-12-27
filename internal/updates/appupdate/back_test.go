package appupdate_test

import (
	"errors"
	"testing"

	"github.com/acasaorg/acasa/internal/updates/appupdate"
)

// updated is a world after a good update, in which people went on saving.
func updated(t *testing.T) (*world, *appupdate.Orchestrator, string) {
	t.Helper()
	w, folder := newWorld(), t.TempDir()
	o := w.start(t, folder)
	if _, err := o.Update(t.Context(), baseRequest(appupdate.StorageBtrfs)); err != nil {
		t.Fatal(err)
	}
	w.save(10)
	w.calls = nil
	return w, o, folder
}

// Somebody asked to go back, it failed, and they went on using the app. A later
// restart must not go back then: nobody agreed to lose what they saved since.
func TestAFailedWayBackIsForgotten(t *testing.T) {
	for _, step := range []string{"close", "stop"} {
		t.Run(step, func(t *testing.T) {
			w, o, folder := updated(t)
			plan, err := o.PlanManualRollback("immich")
			if err != nil {
				t.Fatal(err)
			}
			w.fail[step] = errors.New("not now")
			if _, err := o.ExecuteManualRollback(t.Context(), plan); err == nil {
				t.Fatal("no error")
			}
			w.want(t, "new", 20)
			clear(w.fail)
			w.save(1000)
			if _, err := w.start(t, folder).RecoverAll(t.Context()); err != nil {
				t.Fatal(err)
			}
			w.want(t, "new", 1020)

			// It is still possible, when somebody asks again.
			if plan, err = o.PlanManualRollback("immich"); err != nil {
				t.Fatal(err)
			}
			if _, err := o.ExecuteManualRollback(t.Context(), plan); err != nil {
				t.Fatal(err)
			}
			w.want(t, "old", 10)
		})
	}
}

// The same with a power cut. Docker starts the app again by itself, and its door
// can be open before acasa-hostd looks at its journal.
func TestAPowerCutOnTheWayBackLosesNothingNew(t *testing.T) {
	for at := 1; ; at++ {
		w, o, folder := updated(t)
		plan, err := o.PlanManualRollback("immich")
		if err != nil {
			t.Fatal(err)
		}
		w.cutAt = at
		if !w.cut(func() { _, err = o.ExecuteManualRollback(t.Context(), plan) }) {
			if err != nil || at < 8 {
				t.Fatalf("%d calls, %v", at, err)
			}
			return
		}
		more := w.save(1000)
		if _, err := w.start(t, folder).RecoverAll(t.Context()); err != nil {
			t.Fatalf("cut at call %d: %v", at, err)
		}
		switch {
		case w.running == "new" && more:
			w.want(t, "new", 1020)
		case w.running == "new":
			w.want(t, "new", 20)
		case more && at < 8: // from there on, the old version is open again
			t.Errorf("cut at call %d: what people saved after it is gone", at)
		}
	}
}
