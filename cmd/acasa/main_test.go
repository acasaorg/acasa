package main

import (
	"io"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	var out strings.Builder
	if code := run(t.Context(), []string{"version"}, &out, io.Discard); code != 0 || !strings.HasPrefix(out.String(), "acasa ") {
		t.Errorf("version: code %d, output %q", code, out.String())
	}
	for _, wrong := range [][]string{nil, {"unknown"}, {"install", "now"}, {"install", "--port", "x"}, {"uninstall", "all"}} {
		if code := run(t.Context(), wrong, io.Discard, io.Discard); code != 2 {
			t.Errorf("%q: code %d, want 2", wrong, code)
		}
	}
	for _, args := range [][]string{{"install"}, {"uninstall"}} {
		out.Reset()
		if code := run(t.Context(), args, io.Discard, &out); code != 1 || !strings.Contains(out.String(), "sudo") {
			t.Errorf("%q without root: code %d, output %q", args, code, out.String())
		}
	}
}
