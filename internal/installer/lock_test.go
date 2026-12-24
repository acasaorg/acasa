package installer

import (
	"path/filepath"
	"testing"
)

func TestOneCommandAtATime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	unlock, free, err := lock(path)
	if err != nil || !free {
		t.Fatalf("the first: %v, %v", free, err)
	}
	if _, free, err := lock(path); err != nil || free {
		t.Errorf("a second one at the same time: %v, %v", free, err)
	}
	unlock()
	if _, free, err := lock(path); err != nil || !free {
		t.Errorf("a later one: %v, %v", free, err)
	}
}
