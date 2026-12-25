package platform

import (
	"os/exec"
	"testing"
	"time"
)

func TestAChildThatStays(t *testing.T) {
	defer func(before time.Duration) { waitForChildren = before }(waitForChildren)
	waitForChildren = 50 * time.Millisecond
	start := time.Now()
	if err := output(exec.CommandContext(t.Context(), "sh", "-c", "sleep 5 &")); err == nil || time.Since(start) > 3*time.Second {
		t.Errorf("after %v: %v", time.Since(start), err)
	}
}

func TestFails(t *testing.T) {
	for _, c := range []struct {
		active, restarts string
		fails            bool
	}{
		{"active", "0", false},
		{"inactive", "0", false},
		{"active", "", false},
		{"active", "1", false},
		{"failed", "0", true},
		{"activating", "2", true},
	} {
		if err := fails("x", map[string]string{"ActiveState": c.active, "NRestarts": c.restarts}); (err != nil) != c.fails {
			t.Errorf("%+v: %v", c, err)
		}
	}
}
