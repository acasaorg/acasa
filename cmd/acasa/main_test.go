package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acasaorg/acasa/internal/doctor"
)

func TestRun(t *testing.T) {
	var out strings.Builder
	if code := run(t.Context(), []string{"version"}, &out, io.Discard); code != 0 || !strings.HasPrefix(out.String(), "acasa ") {
		t.Errorf("version: code %d, output %q", code, out.String())
	}
	for _, wrong := range [][]string{nil, {"unknown"}, {"install", "now"}, {"install", "--port", "x"}, {"uninstall", "all"}, {"update", "--now"}, {"update", "a", "b"}} {
		if code := run(t.Context(), wrong, io.Discard, io.Discard); code != 2 {
			t.Errorf("%q: code %d, want 2", wrong, code)
		}
	}
	for _, args := range [][]string{{"install"}, {"uninstall"}, {"update"}, {"update", "x.tar.gz"}, {"update", "--downloaded"}} {
		out.Reset()
		if code := run(t.Context(), args, io.Discard, &out); code != 1 || !strings.Contains(out.String(), "sudo") {
			t.Errorf("%q without root: code %d, output %q", args, code, out.String())
		}
	}
}

func TestDoctorRunsWhenDaemonsAreDown(t *testing.T) {
	var out strings.Builder
	tmp := t.TempDir()
	code := run(t.Context(), []string{
		"doctor", "--json",
		"--data-dir", filepath.Join(tmp, "missing-data"),
		"--host-socket", filepath.Join(tmp, "missing.sock"),
		"--api", "http://127.0.0.1:1",
	}, &out, io.Discard)
	if code != 1 {
		t.Fatalf("code = %d, want 1 when daemons are down; out = %s", code, out.String())
	}
	var report doctor.Report
	if err := json.Unmarshal([]byte(out.String()), &report); err != nil {
		t.Fatalf("decode json: %v (%s)", err, out.String())
	}
	if report.Status != doctor.StatusFail || len(report.Checks) != 11 {
		t.Errorf("unexpected report: %+v", report)
	}
}

func TestDiagWritesBundleWithoutOverwriting(t *testing.T) {
	tmp := t.TempDir()
	bundle := filepath.Join(tmp, "out.tar.gz")
	var out strings.Builder
	code := run(t.Context(), []string{
		"diag",
		"--output", bundle,
		"--data-dir", filepath.Join(tmp, "missing-data"),
		"--host-socket", filepath.Join(tmp, "missing.sock"),
		"--api", "http://127.0.0.1:1",
	}, &out, io.Discard)
	if code != 0 {
		t.Fatalf("diag code = %d, want 0", code)
	}
	if !strings.Contains(out.String(), "acasa-diag/summary.json") || !strings.Contains(out.String(), "look at the files in the bundle before you publish it") {
		t.Errorf("diag stdout should list bundle files and warn before publishing, got:\n%s", out.String())
	}
	info, err := os.Stat(bundle)
	if err != nil || info.Size() == 0 || info.Mode().Perm() != 0o600 {
		t.Fatalf("bundle stat = %v, %v", info, err)
	}
	// Running again to the same path must refuse to overwrite.
	if code := run(t.Context(), []string{"diag", "--output", bundle}, io.Discard, io.Discard); code != 1 {
		t.Errorf("second write code = %d, want 1", code)
	}

	// Writing to stdout ("-") streams gzip bytes directly and prints the notice to stderr.
	var gz bytes.Buffer
	var stderr strings.Builder
	if code := run(t.Context(), []string{
		"diag", "--output", "-",
		"--data-dir", filepath.Join(tmp, "missing-data"),
		"--host-socket", filepath.Join(tmp, "missing.sock"),
		"--api", "http://127.0.0.1:1",
	}, &gz, &stderr); code != 0 || gz.Len() == 0 {
		t.Errorf("diag stdout: code %d, bytes %d", code, gz.Len())
	}
	if !strings.Contains(stderr.String(), "acasa-diag/summary.json") || !strings.Contains(stderr.String(), "look at the files in the bundle before you publish it") {
		t.Errorf("diag stderr should list bundle files and warn before publishing, got:\n%s", stderr.String())
	}
}
