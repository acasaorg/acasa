package platform

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStart(t *testing.T) {
	for name, c := range map[string]struct {
		state string // of the port, after a start that failed
		works int    // the start that works
		tries int
		limit time.Duration
	}{
		"at once":                 {"active", 1, 1, time.Minute},
		"the port is free later":  {"failed", 3, 3, time.Minute},
		"the port is never free":  {"failed", 99, 2, 0},
		"the others were slow":    {"failed", 2, 2, 0},
		"something else is wrong": {"active", 99, 1, time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			log := filepath.Join(folder, "log")
			fake := "#!/bin/sh\nif [ $1 = is-active ]; then echo " + c.state + "; [ " + c.state + " = active ]; exit; fi\n" +
				"echo $* >> " + log + "\n[ $(wc -l < " + log + ") -ge " + string(rune('0'+min(c.works, 9))) + " ]\n"
			if err := os.WriteFile(filepath.Join(folder, "systemctl"), []byte(fake), 0o700); err != nil { //nolint:gosec // a program
				t.Fatal(err)
			}
			t.Setenv("PATH", folder+":"+os.Getenv("PATH"))
			err := start(t.Context(), c.limit, time.Millisecond, "a.socket", "start", "a.socket", "b.service")
			if (err == nil) != (c.works == c.tries) {
				t.Errorf("got %v", err)
			}
			text, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Repeat("start a.socket b.service\n", c.tries); string(text) != want {
				t.Errorf("got %q, want %q", text, want)
			}
		})
	}
}
