package main

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/backup"
	"github.com/acasaorg/acasa/internal/release"
)

// owner reads what the command says, and answers like a person.
type owner struct {
	mu   sync.Mutex
	said strings.Builder
	in   *io.PipeWriter
	// answer gets everything that was said so far. "" says nothing.
	answer func(said string) string
}

func (o *owner) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.said.Write(p)
	if text := o.answer(o.said.String()); text != "" {
		go func() { _, _ = io.WriteString(o.in, text+"\n") }()
	}
	return len(p), nil
}

var (
	keyText  = regexp.MustCompile(`([A-Z0-9]{4}-){6}[A-Z0-9]{4}`)
	askGroup = regexp.MustCompile(`Type group (\d) of the key: $`)
)

// copies answers as somebody who has written the key down.
func copies(said string) string {
	if strings.HasSuffix(said, "written it down. ") {
		return " "
	}
	if m := askGroup.FindStringSubmatch(said); m != nil {
		return strings.ToLower(strings.Split(keyText.FindString(said), "-")[m[1][0]-'1'])
	}
	return ""
}

// newBackups has the real restic. Without root rights no program can run as the
// user acasa, so every backup fails after the setup.
func newBackups(t *testing.T) *backups {
	t.Helper()
	paths := release.At(t.TempDir())
	for _, folder := range []string{paths.Core, paths.Hostd, paths.Updater, filepath.Dir(paths.Alone)} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s := backup.New(paths, t.TempDir(), "1.2.3")
	restic, err := filepath.Abs("../../bin/acasa-restic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(restic); err != nil {
		t.Fatal("build restic first: make restic")
	}
	s.Restic = restic
	return &backups{server: s, patience: time.Minute, sameDisk: func(string, string) bool { return false }}
}

func (b *backups) with(t *testing.T, answer func(string) string, what, folder string) (string, error) {
	t.Helper()
	r, w := io.Pipe()
	o := &owner{in: w, answer: answer}
	b.in, b.out = bufio.NewReader(r), o
	ctx, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	err := b.do(ctx, what, folder)
	return o.said.String(), err
}

func TestBackupSetup(t *testing.T) {
	t.Parallel()
	b := newBackups(t)
	silent := func(string) string { return "" }
	if _, err := b.with(t, silent, "status", ""); err == nil || !strings.Contains(err.Error(), "acasa backup setup") {
		t.Errorf("status without a setup: %v", err)
	}
	disk := t.TempDir()
	if _, err := b.with(t, silent, "setup", filepath.Join(disk, "not/there")); err == nil || !strings.Contains(err.Error(), "Is the disk connected?") {
		t.Errorf("a missing disk: %v", err)
	}

	// Somebody who didn't write the key down gets no backups.
	first := filepath.Join(disk, "first")
	said, err := b.with(t, func(said string) string {
		if strings.HasSuffix(said, "written it down. ") || askGroup.MatchString(said) {
			return "0000"
		}
		return ""
	}, "setup", first)
	if err == nil || strings.Count(said, "That isn't group") != tries {
		t.Errorf("a wrong key: %v\n%s", err, said)
	}
	if left, err := os.ReadDir(first); err != nil || len(left) != 0 {
		t.Errorf("the folder has %v, %v", left, err)
	}
	if _, err := b.server.Place(); err == nil {
		t.Error("a folder is set up")
	}

	said, err = b.with(t, copies, "setup", first)
	if err == nil || !strings.Contains(err.Error(), "the folder is set up, but the first backup didn't work") {
		t.Fatalf("setup: %v\n%s", err, said)
	}
	key := keyText.FindString(said)
	place, err := b.server.Place()
	if err != nil || place.Folder != first || place.Key.Reveal() != key {
		t.Errorf("the place is %v, %v", place.Folder, err)
	}
	if said, err := b.with(t, silent, "status", ""); err == nil || !strings.Contains(said, "none yet") || strings.Contains(said, key) {
		t.Errorf("status: %v\n%s", err, said)
	}
	if _, err := b.with(t, silent, "setup", first); err == nil {
		t.Error("the same folder can be set up again")
	}

	// Another folder needs a yes, and the old key stays.
	b.sameDisk = func(string, string) bool { return true }
	second := filepath.Join(disk, "second")
	if _, err := b.with(t, func(said string) string {
		if strings.HasSuffix(said, "go on: ") {
			return "no"
		}
		return ""
	}, "setup", second); err == nil || err.Error() != "nothing has changed" {
		t.Errorf("without a yes: %v", err)
	}
	yes := func(said string) string {
		if strings.HasSuffix(said, "go on: ") {
			return "yes"
		}
		return copies(said)
	}
	if said, err := b.with(t, yes, "setup", second); err == nil || !strings.Contains(said, "on the same disk") || !strings.Contains(said, "backups went to "+first) {
		t.Errorf("another folder: %v\n%s", err, said)
	}
	if said, err := b.with(t, silent, "key", ""); err != nil || strings.Index(said, key) < 10 || len(keyText.FindAllString(said, -1)) != 2 {
		t.Errorf("key: %v\n%s", err, said)
	}

	// Back to the first folder, with its own key.
	said, err = b.with(t, func(said string) string {
		if strings.HasSuffix(said, "Recovery key: ") {
			switch strings.Count(said, "Recovery key: ") {
			case 1:
				return "what?"
			case 2:
				return backup.NewKey().Reveal()
			}
			return key
		}
		return yes(said)
	}, "setup", first)
	if err == nil || !strings.Contains(said, backup.ErrBadKey.Error()) || !strings.Contains(said, backup.ErrWrongKey.Error()) {
		t.Errorf("the first folder again: %v\n%s", err, said)
	}
	if got, err := b.server.Place(); err != nil || got != place {
		t.Errorf("the place is %v, %v", got, err)
	}
}
