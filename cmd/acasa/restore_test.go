package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/backup"
	"github.com/acasaorg/acasa/internal/backup/dbcopy"
	"github.com/acasaorg/acasa/internal/installer"
	"github.com/acasaorg/acasa/internal/release"
)

type fakeRestore struct {
	file        string
	admins      installer.Admins
	code        string
	err         error
	ran, closed bool
}

func (f *fakeRestore) Database() string { return f.file }

func (f *fakeRestore) Plan([]string, *release.Before) installer.Admins { return f.admins }

func (f *fakeRestore) Run(_ context.Context, admins installer.Admins, tell func(string)) error {
	if f.ran = true; admins != f.admins {
		return errors.New("another plan than the one that was shown")
	}
	if f.code != "" {
		tell(f.code)
	}
	return f.err
}

func (f *fakeRestore) Close() error {
	f.closed = true
	return nil
}

func (b *backups) talk(t *testing.T, answers string, do func(context.Context) error) (string, error) {
	t.Helper()
	said := &strings.Builder{}
	b.in, b.out = bufio.NewReader(strings.NewReader(answers)), said
	ctx, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	err := do(ctx)
	return said.String(), err
}

func TestTheQuestionBeforeARestore(t *testing.T) {
	t.Parallel()
	ana, ion := dbcopy.Account{ID: "A", Name: "Ana", Role: "admin"}, dbcopy.Account{ID: "I", Name: "Ion\x1b[2J", Role: "member"}
	for name, c := range map[string]struct {
		answer string
		f      fakeRestore
		fetch  error
		says   string
		err    string
		ran    bool
	}{
		"yes":             {"yes\n", fakeRestore{}, nil, "acasa has the restored data", "", true},
		"no":              {"no\n", fakeRestore{}, nil, `"Ana", "Ion\x1b[2J"`, "nothing has changed", false},
		"no answer":       {"", fakeRestore{}, nil, "", "nothing has changed", false},
		"a bad backup":    {"yes\n", fakeRestore{}, backup.ErrDamaged, "", "nothing has changed", false},
		"a new owner":     {"yes\n", fakeRestore{admins: installer.Leave, code: "K7QF"}, nil, "NONE OF THEM", "", true},
		"the code":        {"yes\n", fakeRestore{admins: installer.NewCode, code: "K7QF"}, nil, "enter the setup code K7QF\nThen type one of these names with a new password, and you have that account again: \"Ana\"", "", true},
		"it didn't work":  {"yes\n", fakeRestore{err: errors.New("it hangs")}, nil, "", "it hangs", true},
		"nobody knows":    {"yes\n", fakeRestore{code: "K7QF", err: errors.New("it hangs")}, nil, "If the restore works, acasa waits for its owner with this setup code:\n\n  K7QF", "it hangs", true},
		"no answer after": {"yes\n", fakeRestore{err: fmt.Errorf("%w, but nothing answers", installer.ErrRestored)}, nil, "acasa has the restored data", "nothing answers", true},
		"the admins back": {"yes\n", fakeRestore{admins: installer.Return}, nil, "The admins from before the restore come back", "", true},
	} {
		b := newBackups(t)
		b.begin = func(context.Context) (restoring, error) { return &c.f, nil }
		worked := false
		said, err := b.talk(t, c.answer, func(ctx context.Context) error {
			return b.replace(ctx, nil, "", func(string) ([]dbcopy.Account, error) { return []dbcopy.Account{ana, ion}, c.fetch },
				func() error { worked = true; return nil })
		})
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) || !strings.Contains(said, c.says) {
			t.Errorf("%s: %v\n%s", name, err, said)
		}
		if c.f.ran != c.ran || !c.f.closed || worked != (err == nil || errors.Is(err, installer.ErrRestored)) {
			t.Errorf("%s: ran %v, closed %v, worked %v", name, c.f.ran, c.f.closed, worked)
		}
		if strings.Contains(said, "\x1b") {
			t.Errorf("%s: a name from the backup controls the terminal", name)
		}
	}
}

func TestChooseABackup(t *testing.T) {
	t.Parallel()
	b := newBackups(t)
	if _, err := b.talk(t, "", func(ctx context.Context) error { return b.restore(ctx, "") }); err == nil || !strings.Contains(err.Error(), "--folder") {
		t.Errorf("without a setup: %v", err)
	}
	folder := filepath.Join(t.TempDir(), "backups")
	if err := makeFolder(folder); err != nil {
		t.Fatal(err)
	}
	key := backup.NewKey()
	if _, err := b.server.Create(t.Context(), folder, key); err != nil {
		t.Fatal(err)
	}
	_, err := b.talk(t, key.Reveal()+"\n", func(ctx context.Context) error { return b.restore(ctx, folder) })
	if err == nil || !strings.Contains(err.Error(), "there is no backup") {
		t.Errorf("an empty folder: %v", err)
	}
	if _, err := b.talk(t, "", b.undo); !errors.Is(err, backup.ErrNoBefore) {
		t.Errorf("nothing to undo: %v", err)
	}
	for _, args := range [][]string{{"now"}, {"--undo", "--folder", "/x"}} {
		if err := runRestore(t.Context(), args, io.Discard, io.Discard); !errors.Is(err, errUsage) {
			t.Errorf("%v: %v", args, err)
		}
	}
}
