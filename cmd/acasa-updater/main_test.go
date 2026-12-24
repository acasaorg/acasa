package main

import (
	"io"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	var out strings.Builder
	if code := run(t.Context(), []string{"version"}, &out, io.Discard); code != 0 || !strings.HasPrefix(out.String(), "acasa-updater ") {
		t.Errorf("version: code %d, output %q", code, out.String())
	}
	if code := run(t.Context(), []string{"unknown"}, io.Discard, io.Discard); code != 2 {
		t.Errorf("unknown command: code %d, want 2", code)
	}
}
