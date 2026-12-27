package release_test

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/acasaorg/acasa/internal/platform"
	"github.com/acasaorg/acasa/internal/release"
)

// A program that is just being started has a copy of every open file for a
// moment, so closing the file alone doesn't end the lock.
func TestALockEndsWhileAnotherProgramStarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	stop := make(chan struct{})
	var starting sync.WaitGroup
	for range 8 {
		starting.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = platform.Version(t.Context(), "true")
				}
			}
		})
	}
	defer starting.Wait()
	defer close(stop)
	for i := range 20_000 {
		unlock, free, err := release.Lock(path)
		if err != nil {
			t.Fatal(err)
		}
		if !free {
			t.Fatalf("still locked at try %d", i)
		}
		unlock()
	}
}
