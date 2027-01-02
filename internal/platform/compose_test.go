package platform

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestComposeCleanEnvAndRedactedErrors(t *testing.T) {
	t.Setenv("HOST_SECRET_SHOULD_NOT_LEAK", "super-secret-value")

	dir := t.TempDir()
	logFile := filepath.Join(dir, "capture.txt")
	script := filepath.Join(dir, "fake-compose")
	body := `#!/bin/sh
echo "ARGS=$*" > "` + logFile + `"
echo "PWD=$(pwd)" >> "` + logFile + `"
env >> "` + logFile + `"
if [ "$7" = "fail-secret" ]; then
  echo "error near SECRET_LEAK_XYZ=123" >&2
  exit 1
fi
if [ "$7" = "fail-nospace" ]; then
  echo "write /var/lib/docker: no space left on device" >&2
  exit 1
fi
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	composeFile := filepath.Join(dir, "resolved.yaml")
	if err := os.WriteFile(composeFile, []byte("name: demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	c := Compose{
		Program: script,
		Dir:     dir,
		Socket:  "/run/test-docker.sock",
		Project: "uptime-kuma",
		File:    composeFile,
		Args:    []string{"up", "-d"},
	}
	if err := c.Run(t.Context()); err != nil {
		t.Fatalf("Compose.Run: %v", err)
	}
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "HOST_SECRET_SHOULD_NOT_LEAK") {
		t.Errorf("host env leaked into compose:\n%s", text)
	}
	for _, want := range []string{
		"ARGS=--env-file /dev/null -p uptime-kuma -f " + composeFile + " up -d",
		"DOCKER_CONFIG=/nonexistent",
		"DOCKER_HOST=unix:///run/test-docker.sock",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}

	c.Args = []string{"fail-secret"}
	err = c.Run(t.Context())
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "SECRET_LEAK_XYZ") {
		t.Errorf("compose stderr leaked into error: %v", err)
	}

	c.Args = []string{"fail-nospace"}
	if err := c.Run(t.Context()); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("expected ErrNoSpace, got %v", err)
	}
}
