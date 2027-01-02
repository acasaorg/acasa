package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acasaorg/acasa/internal/channel"
)

func TestTheListGoesLastAndOnlyAfterAYes(t *testing.T) {
	for name, value := range map[string]string{
		"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_AUTHOR_NAME": "Test", "GIT_AUTHOR_EMAIL": "test@example.com",
		"GIT_COMMITTER_NAME": "Test", "GIT_COMMITTER_EMAIL": "test@example.com",
	} {
		t.Setenv(name, value)
	}
	hub := filepath.Join(t.TempDir(), "hub.git")
	if _, err := output(t.Context(), "", "git", "init", "--quiet", "--bare", hub); err != nil {
		t.Fatal(err)
	}
	published := func() string {
		t.Helper()
		out, err := output(t.Context(), hub, "git", "for-each-ref", "--format=%(contents:subject)")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	try := func(answer, text string, upload error) error {
		t.Helper()
		j := job{
			repository: hub, folder: filepath.Join(t.TempDir(), "work"), word: "v1.0.0", message: text,
			in: bufio.NewReader(strings.NewReader(answer)), out: &bytes.Buffer{},
		}
		j.upload = func(context.Context) error {
			if published() == text {
				t.Error("the list was there before the archives")
			}
			return upload
		}
		return j.do(t.Context(), func() error {
			return os.WriteFile(filepath.Join(j.folder, "list"), []byte(text), 0o600)
		})
	}
	for _, answer := range []string{"", "\n", "yes\n", "v1.0.0"} {
		if try(answer, "one", nil) == nil || published() != "" {
			t.Errorf("%q was enough", answer)
		}
	}
	if try("v1.0.0\n", "one", errors.New("no internet")) == nil || published() != "" {
		t.Error("the list is out without its archives")
	}
	for _, text := range []string{"one", "two"} { // a new branch, and one that is there
		if err := try("v1.0.0\n", text, nil); err != nil || published() != text {
			t.Errorf("got %v, and %q is there", err, published())
		}
	}
}

func TestTheReleaseOnGitHubIsTheSame(t *testing.T) {
	want := map[string]channel.Archive{"amd64": {Size: 1, SHA256: "aa"}}
	for text, good := range map[string]bool{
		`{"isDraft":false,"assets":[{"name":"acasa-v1.0.0-linux-amd64.tar.gz","digest":"sha256:aa"}]}`: true,
		`{"isDraft":true,"assets":[{"name":"acasa-v1.0.0-linux-amd64.tar.gz","digest":"sha256:aa"}]}`:  false,
		`{"isDraft":false,"assets":[{"name":"acasa-v1.0.0-linux-amd64.tar.gz","digest":"sha256:bb"}]}`: false,
		`{"isDraft":false,"assets":[]}`: false,
	} {
		if err := same([]byte(text), "v1.0.0", want); (err == nil) != good {
			t.Errorf("%s: %v", text, err)
		}
	}
}
