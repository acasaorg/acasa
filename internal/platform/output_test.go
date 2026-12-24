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
