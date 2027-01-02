package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/backup/dbcopy"
	"github.com/acasaorg/acasa/internal/backup/space"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/platform"
	"github.com/acasaorg/acasa/internal/release"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wants(t *testing.T, what string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("%s: got %v, want %v", what, err, want)
	}
}

// newServer has an account, an audit log and credentials, and uses the real
// restic. acasad's part runs in this process.
func newServer(t *testing.T) *Server {
	t.Helper()
	restic, err := filepath.Abs("../../bin/acasa-restic")
	must(t, err)
	if _, err := os.Stat(restic); err != nil {
		t.Fatal("build restic first: make restic")
	}
	paths := release.At(t.TempDir())
	for _, folder := range []string{paths.Core, filepath.Join(paths.Hostd, "state"), paths.Updater, filepath.Dir(paths.Alone)} {
		must(t, os.MkdirAll(folder, 0o700))
	}
	s := New(paths, "", "1.2.3")
	s.Restic = restic
	s.acasad = func(ctx context.Context, in io.Reader, out io.Writer, args ...string) error {
		var err error
		switch args[0] {
		case "--send-copy":
			err = dbcopy.Send(ctx, args[2], out)
		case "--prepare-copy":
			size := int64(0)
			if len(args) == 5 {
				size, err = strconv.ParseInt(args[4], 10, 64)
			}
			err = errors.Join(err, dbcopy.Prepare(ctx, args[2], in, size, out))
		}
		if errors.Is(err, database.ErrNewer) {
			return &platform.Exit{Program: "acasad", Code: dbcopy.ExitNewer}
		}
		return err
	}
	addAccount(t, s, "Ana")
	must(t, os.WriteFile(filepath.Join(paths.Hostd, auditFile), []byte("{\"n\":1}\n{\"n\":2}\n{\"half"), 0o600))
	must(t, os.WriteFile(filepath.Join(paths.Hostd, "state/admin-credentials.json"), []byte("CREDENTIALS"), 0o600))
	s.hostd = func() (host, func() error, error) { return &fakeHost{}, func() error { return nil }, nil }
	return s
}

func addAccount(t *testing.T, s *Server, name string) {
	t.Helper()
	d, err := database.Open(t.Context(), s.database(), db.Migrations())
	must(t, err)
	must(t, d.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), "INSERT INTO accounts (id, name, name_key, role, created_at) VALUES (?1, ?1, ?1, 'member', 1)", name)
		return err
	}))
	must(t, d.Close())
}

func newPlace(t *testing.T, s *Server) Place {
	t.Helper()
	folder := filepath.Join(t.TempDir(), "backups")
	must(t, os.Mkdir(folder, 0o700))
	p, err := s.Create(t.Context(), folder, NewKey())
	must(t, err)
	return p
}

func newBackup(t *testing.T, s *Server, p Place) Good {
	t.Helper()
	good, err := s.Make(t.Context(), p)
	must(t, err)
	return good
}

func names(good Good) (all []string) {
	for _, a := range good.Accounts {
		all = append(all, a.Name)
	}
	return all
}

// nothingLeft says that no copy of the database stays behind.
func nothingLeft(t *testing.T, s *Server) {
	t.Helper()
	if _, err := os.Stat(s.work()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("work is still there: %v", err)
	}
}

func TestMakeAndFetch(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	p := newPlace(t, s)
	first := newBackup(t, s, p)
	addAccount(t, s, "Ion")
	second := newBackup(t, s, p)
	nothingLeft(t, s)

	if first.Set.Version != "1.2.3" || first.Set.Server != second.Set.Server || first.Set.ID == second.Set.ID {
		t.Errorf("sets %+v and %+v", first.Set, second.Set)
	}
	entries, err := s.List(t.Context(), p)
	must(t, err)
	if len(entries) != 2 || entries[0].Snapshot != first.Snapshot || entries[1].Snapshot != second.Snapshot {
		t.Errorf("entries %v", entries)
	}

	live, err := os.ReadFile(s.database())
	must(t, err)
	to := filepath.Join(t.TempDir(), "acasa.db")
	good, err := s.Fetch(t.Context(), p, first.Snapshot, to)
	must(t, err)
	if !slices.Equal(names(good), []string{"Ana"}) {
		t.Errorf("accounts %v", good.Accounts)
	}
	d, err := database.Open(t.Context(), to, db.Migrations())
	must(t, err)
	var n int
	must(t, d.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM accounts").Scan(&n))
	must(t, d.Close())
	if n != 1 {
		t.Errorf("%d accounts in the file", n)
	}
	if now, _ := os.ReadFile(s.database()); !bytes.Equal(now, live) {
		t.Error("the live database changed")
	}
	// A file that exists is never replaced.
	_, err = s.Fetch(t.Context(), p, second.Snapshot, to)
	wants(t, "a file in the way", err, fs.ErrExist)
	must(t, s.CheckAll(t.Context(), p))
	nothingLeft(t, s)
}

func TestWhatIsInASet(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	p := newPlace(t, s)
	good := newBackup(t, s, p)
	found, err := s.names(t.Context(), p, good.Snapshot)
	must(t, err)
	slices.Sort(found)
	if !slices.Equal(found, []string{databaseFile, auditFile, setFile}) {
		t.Errorf("the backup holds %v", found)
	}
	for _, name := range found {
		var text bytes.Buffer
		must(t, s.read(t.Context(), p, good.Snapshot, name, &text, 1<<20))
		if strings.Contains(text.String(), "CREDENTIALS") {
			t.Errorf("%s holds the admin credentials", name)
		}
		if name == auditFile && text.String() != "{\"n\":1}\n{\"n\":2}\n" {
			t.Errorf("the audit log is %q", text.String())
		}
	}

	// A new server has no audit log yet.
	must(t, os.Remove(filepath.Join(s.Paths.Hostd, auditFile)))
	newBackup(t, s, p)
}

// TestStateHasNothingElse fails when acasa-hostd keeps a new file in its folder
// "state". Whoever adds one has to decide whether it belongs in a backup.
func TestStateHasNothingElse(t *testing.T) {
	t.Parallel()
	decided := []string{
		"state/admin-credentials.json", // never in a backup
		"state/linux-users.json",       // has to be in it as soon as something writes it
	}
	files, err := filepath.Glob("../hostd/*.go")
	must(t, err)
	seen := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		text, err := os.ReadFile(file)
		must(t, err)
		for _, m := range regexp.MustCompile(`"(state/[^"]+)"`).FindAllStringSubmatch(string(text), -1) {
			seen++
			if !slices.Contains(decided, m[1]) {
				t.Errorf("%s: does %s belong in a backup? See docs/architecture/backups.md", file, m[1])
			}
		}
	}
	if seen == 0 {
		t.Error("found no file in state, so this test looks at the wrong place")
	}
}

func TestKeys(t *testing.T) {
	t.Parallel()
	key := NewKey()
	if !regexp.MustCompile(`^([A-HJKMNP-Z2-9]{4}-){6}[A-HJKMNP-Z2-9]{4}$`).MatchString(key.Reveal()) {
		t.Errorf("key %q", key.Reveal())
	}
	typed, err := ParseKey(" " + strings.ToLower(strings.ReplaceAll(key.Reveal(), "-", " ")) + "\n")
	must(t, err)
	if typed != key {
		t.Error("the typed key is another one")
	}
	for _, bad := range []string{"", key.Reveal()[1:], key.Reveal() + "A", "0" + key.Reveal()[1:], "é" + key.Reveal()[2:]} {
		if _, err := ParseKey(bad); !errors.Is(err, ErrBadKey) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	var log bytes.Buffer
	p := Place{Folder: "/x", Key: key}
	slog.New(slog.NewTextHandler(&log, nil)).Info("x", "key", key, "place", p)
	slog.New(slog.NewJSONHandler(&log, nil)).Info("x", "key", key, "place", p)
	text, err := json.Marshal(p)
	must(t, err)
	if all := log.String() + string(text) + fmt.Sprintf("%v %+v %#v %s", p, p, p, key); strings.Contains(all, key.Reveal()[:9]) {
		t.Errorf("the key shows up in %s", all)
	}
}

func TestWrongOrDamagedKey(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	p := newPlace(t, s)
	good := newBackup(t, s, p)
	other := p
	other.Key = NewKey()
	_, err := s.Make(t.Context(), other)
	wants(t, "making with a wrong key", err, ErrWrongKey)
	if strings.Contains(err.Error(), other.Key.Reveal()) {
		t.Error("the error holds the key")
	}
	_, err = s.Test(t.Context(), other, good.Snapshot)
	wants(t, "testing with a wrong key", err, ErrWrongKey)

	keys, err := filepath.Glob(filepath.Join(p.Folder, "keys/*"))
	must(t, err)
	flipByte(t, keys[0])
	_, err = s.Test(t.Context(), p, good.Snapshot)
	wants(t, "a damaged key file", err, ErrDamaged)
	must(t, os.Remove(keys[0]))
	_, err = s.Test(t.Context(), p, good.Snapshot)
	wants(t, "a missing key file", err, ErrDamaged)
}

func flipByte(t *testing.T, path string) {
	t.Helper()
	text, err := os.ReadFile(path)
	must(t, err)
	text[len(text)/2] ^= 1
	must(t, os.Chmod(path, 0o600))
	must(t, os.WriteFile(path, text, 0o600))
}

func copyFolder(t *testing.T, from string) string {
	t.Helper()
	to := filepath.Join(t.TempDir(), "copy")
	must(t, os.CopyFS(to, os.DirFS(from)))
	must(t, os.Chmod(to, 0o700))
	return to
}

// TestADamagedFolder changes, shortens and removes every file in the folder, one
// at a time. No restore of the backup may give something else than what went in.
func TestADamagedFolder(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	p := newPlace(t, s)
	good := newBackup(t, s, p)
	var files []string
	must(t, filepath.WalkDir(p.Folder, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			name, _ := filepath.Rel(p.Folder, path)
			files = append(files, name)
		}
		return err
	}))
	if len(files) < 5 { // config, a key, an index, a snapshot, and packs
		t.Fatalf("only %v", files)
	}
	for _, name := range files {
		for what, harm := range map[string]func(string) error{
			"changed": func(path string) error { flipByte(t, path); return nil },
			"shorter": func(path string) error {
				return errors.Join(os.Chmod(path, 0o600), os.Truncate(path, 10))
			},
			"missing": os.Remove,
		} {
			harmed := p
			harmed.Folder = copyFolder(t, p.Folder)
			must(t, harm(filepath.Join(harmed.Folder, name)))
			whole := s.CheckAll(t.Context(), harmed)
			got, err := s.Test(t.Context(), harmed, good.Snapshot)
			if whole == nil && what != "missing" {
				t.Errorf("%s %s: CheckAll noticed nothing", what, name)
			}
			// restic can do without some files. Then the backup must be whole.
			if err == nil && (got.Set.ID != good.Set.ID || !slices.Equal(got.Accounts, good.Accounts)) {
				t.Errorf("%s %s: read something else", what, name)
			}
			if err == nil && !strings.HasPrefix(name, "index/") && what == "missing" {
				t.Errorf("%s %s: the test noticed nothing", what, name)
			}
			if errors.Is(err, ErrWrongKey) {
				t.Errorf("%s %s: it blames the key", what, name)
			}
		}
	}
	nothingLeft(t, s)
}

// put saves a folder that somebody with the key prepared.
func put(t *testing.T, s *Server, p Place, files map[string]string) string {
	t.Helper()
	folder := t.TempDir()
	var top []string
	for name, text := range files {
		path := filepath.Join(folder, name)
		must(t, os.MkdirAll(filepath.Dir(path), 0o700))
		must(t, os.WriteFile(path, []byte(text), 0o600))
		if first, _, _ := strings.Cut(name, "/"); !slices.Contains(top, first) {
			top = append(top, first)
		}
	}
	snapshot, err := s.save(t.Context(), p, folder, top)
	must(t, err)
	return snapshot
}

func TestPreparedBackups(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	p := newPlace(t, s)
	good := newBackup(t, s, p)
	files := map[string]string{}
	for _, name := range []string{databaseFile, auditFile, setFile} {
		var text strings.Builder
		must(t, s.read(t.Context(), p, good.Snapshot, name, &text, 1<<30))
		files[name] = text.String()
	}
	with := func(changes ...string) map[string]string {
		all := map[string]string{}
		for name, text := range files {
			all[name] = text
		}
		for i := 0; i < len(changes); i += 2 {
			if all[changes[i]] = changes[i+1]; changes[i+1] == "" {
				delete(all, changes[i])
			}
		}
		return all
	}
	set := func(old, replacement string) string {
		text := strings.Replace(files[setFile], old, replacement, 1)
		if text == files[setFile] {
			t.Fatalf("%q isn't in set.json", old)
		}
		return text
	}
	if _, err := s.Test(t.Context(), p, put(t, s, p, files)); err != nil {
		t.Fatalf("the same files again: %v", err)
	}
	size := fmt.Sprintf(`"size": %d`, len(files[databaseFile]))
	for name, c := range map[string]struct {
		files map[string]string
		want  error
	}{
		"a file is missing":     {with(auditFile, ""), ErrDamaged},
		"no list":               {with(setFile, ""), ErrDamaged},
		"one file more":         {with("admin-credentials.json", "{}"), ErrDamaged},
		"a folder":              {with("etc/passwd", "root"), ErrDamaged},
		"another audit log":     {with(auditFile, "{\"n\":1}\n{\"n\":3}\n"), ErrDamaged},
		"a longer file":         {with(auditFile, files[auditFile]+"{}\n"), ErrDamaged},
		"a shorter file":        {with(auditFile, "{\"n\":1}\n"), ErrDamaged},
		"a huge list":           {with(setFile, strings.Repeat(" ", maxSetFile+1)), ErrDamaged},
		"no JSON":               {with(setFile, "hello"), ErrDamaged},
		"a newer format":        {with(setFile, set(`"format": 2`, `"format": 3`)), ErrNewer},
		"no format":             {with(setFile, set(`"format": 2`, `"format": 0`)), ErrDamaged},
		"a name that leads out": {with(setFile, set(`"acasa.db"`, `"../acasa.db"`)), ErrDamaged},
		"the same file twice":   {with(setFile, set(`"audit.jsonl"`, `"acasa.db"`)), ErrDamaged},
		"larger than the disk":  {with(setFile, set(size, `"size": 4000000000000000000`)), space.ErrFull},
	} {
		if _, err := s.Test(t.Context(), p, put(t, s, p, c.files)); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
	}
	nothingLeft(t, s)
}

func TestANewerDatabase(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	p := newPlace(t, s)
	d, err := database.Open(t.Context(), s.database(), db.Migrations())
	must(t, err)
	must(t, d.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), "PRAGMA user_version = 999")
		return err
	}))
	must(t, d.Close())
	_, err = s.Make(t.Context(), p)
	wants(t, "a newer database", err, ErrNewer)
	nothingLeft(t, s)
}

// TestHostileFolder puts things into the folder that would stop a program, or
// lead it somewhere else.
func TestHostileFolder(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	p := newPlace(t, s)
	good := newBackup(t, s, p)
	outside := filepath.Join(t.TempDir(), "outside")
	must(t, os.WriteFile(outside, []byte("mine"), 0o600))
	for name, prepare := range map[string]func(folder string) error{
		"a pipe":          func(folder string) error { return syscall.Mkfifo(filepath.Join(folder, "snapshots/x"), 0o600) },
		"a link":          func(folder string) error { return os.Symlink(outside, filepath.Join(folder, "index/x")) },
		"a linked folder": func(folder string) error { return os.Symlink(filepath.Dir(outside), filepath.Join(folder, "data/zz")) },
		"a linked config": func(folder string) error {
			return errors.Join(os.Remove(filepath.Join(folder, "config")), os.Symlink(outside, filepath.Join(folder, "config")))
		},
	} {
		bad := p
		bad.Folder = copyFolder(t, p.Folder)
		must(t, prepare(bad.Folder))
		_, err := s.Test(t.Context(), bad, good.Snapshot)
		wants(t, name, err, ErrDamaged)
		_, err = s.Make(t.Context(), bad)
		wants(t, name, err, ErrDamaged)
	}

	link := filepath.Join(t.TempDir(), "link")
	must(t, os.Symlink(p.Folder, link))
	open := filepath.Join(t.TempDir(), "open")
	must(t, os.Mkdir(open, 0o700))
	must(t, os.Chmod(open, 0o777))
	within := filepath.Join(open, "within")
	must(t, os.Mkdir(within, 0o700))
	for _, folder := range []string{"", "/", "backups", p.Folder + "/", link, open, within, s.Paths.Home, s.Paths.Home + "/backups", outside, "/tmp/a:b", "/tmp/%n", "/tmp/a\nb"} {
		_, err := s.Create(t.Context(), folder, NewKey())
		wants(t, fmt.Sprintf("%q", folder), err, ErrFolder)
	}
	_, err := s.Test(t.Context(), p, "latest")
	if err == nil {
		t.Error("took a name for the ID of a backup")
	}
	if text, _ := os.ReadFile(outside); string(text) != "mine" {
		t.Errorf("the file outside is now %q", text)
	}
}

// TestMissingDisk never fills an empty folder, which is what stays when a disk
// isn't connected.
func TestMissingDisk(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	p := newPlace(t, s)
	newBackup(t, s, p)
	away := p.Folder + ".away"
	must(t, os.Rename(p.Folder, away)) //nolint:forbidigo // our own test folder
	_, err := s.Make(t.Context(), p)
	wants(t, "no folder", err, ErrNoBackups)
	must(t, os.MkdirAll(filepath.Join(p.Folder, "lost+found"), 0o700))
	_, err = s.Make(t.Context(), p)
	wants(t, "an empty folder", err, ErrNoBackups)
	if left, _ := os.ReadDir(p.Folder); len(left) != 1 {
		t.Errorf("the empty folder has %v", left)
	}

	other, err := s.Create(t.Context(), p.Folder, p.Key) // another disk, even with the same key
	must(t, err)
	_, err = s.Make(t.Context(), p)
	wants(t, "other backups", err, ErrOtherBackups)
	_, err = s.Create(t.Context(), other.Folder, p.Key)
	wants(t, "a second time", err, ErrFolder)
	must(t, os.Remove(filepath.Join(other.Folder, "config")))
	_, err = s.Make(t.Context(), other)
	wants(t, "no config", err, ErrDamaged)
}

func TestUpdatesAndBackupsWait(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	p := newPlace(t, s)
	unlock, err := lock(s.Paths.Alone)
	must(t, err)
	if _, err := s.Make(t.Context(), p); err == nil {
		t.Error("made a backup during an install")
	}
	unlock()

	journal := filepath.Join(s.Paths.Updater, "journal.json")
	must(t, os.WriteFile(journal, nil, 0o600))
	_, err = s.Make(t.Context(), p)
	wants(t, "an open update", err, ErrUpdateOpen)
	must(t, os.Remove(journal))

	unlock, err = lock(filepath.Join(s.own(), "lock"))
	must(t, err)
	_, err = s.Make(t.Context(), p)
	wants(t, "another backup", err, ErrBusy)
	unlock()

	// Once the set is gathered, an update may begin.
	s.acasad = func(old func(context.Context, io.Reader, io.Writer, ...string) error) func(context.Context, io.Reader, io.Writer, ...string) error {
		return func(ctx context.Context, in io.Reader, out io.Writer, args ...string) error {
			unlock, err := lock(s.Paths.Alone)
			if free := err == nil; free != (args[0] == "--prepare-copy") {
				t.Errorf("%s: the lock for updates is free: %v", args[0], free)
			}
			if err == nil {
				unlock()
			}
			return old(ctx, in, out, args...)
		}
	}(s.acasad)
	newBackup(t, s, p)
}

// TestStoppedAtAnyMoment kills restic and everything around it, again and again.
func TestStoppedAtAnyMoment(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	p := newPlace(t, s)
	first := newBackup(t, s, p)
	begin := time.Now()
	newBackup(t, s, p)
	whole := time.Since(begin)
	const moments = 12
	stopped := 0
	for i := range moments {
		ctx, stop := context.WithTimeout(t.Context(), whole*time.Duration(i+1)/moments)
		if _, err := s.Make(ctx, p); err != nil {
			stopped++
		}
		stop()
		nothingLeft(t, s)
	}
	if stopped < moments/3 {
		t.Errorf("only %d were stopped", stopped)
	}
	// What a power cut leaves, as it was seen with a killed restic.
	half := filepath.Join(p.Folder, "data/00", strings.Repeat("0a", 32)+"-tmp-123")
	fresh := strings.Replace(half, "-tmp-123", "-tmp-124", 1)
	must(t, os.WriteFile(half, []byte("half"), 0o600))
	must(t, os.WriteFile(fresh, []byte("half"), 0o600))
	old := time.Now().Add(-25 * time.Hour)
	must(t, os.Chtimes(half, old, old))
	must(t, os.MkdirAll(filepath.Join(s.work(), "set"), 0o700))
	must(t, os.WriteFile(filepath.Join(s.work(), "set", databaseFile), []byte("half"), 0o600))

	newBackup(t, s, p)
	if _, err := os.Stat(half); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the half-written file is still there: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("a file that somebody may be writing is gone: %v", err)
	}
	must(t, s.CheckAll(t.Context(), p))
	entries, err := s.List(t.Context(), p)
	must(t, err)
	for _, e := range entries { // what is in the list is whole
		if _, err := s.Test(t.Context(), p, e.Snapshot); err != nil {
			t.Errorf("%s: %v", e.Snapshot, err)
		}
	}
	if entries[0].Snapshot != first.Snapshot {
		t.Error("the first backup is gone")
	}
}

// TestTheTestCompares has a disk that loses what restic has just written, and a
// database that doesn't open. Neither counts as a backup.
func TestTheTestCompares(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	p := newPlace(t, s)
	newBackup(t, s, p)
	bad := *s
	bad.Restic = filepath.Join(t.TempDir(), "restic")
	must(t, os.WriteFile(bad.Restic, []byte(`#!/bin/sh
"`+s.Restic+`" "$@" || exit
case " $* " in *" backup "*) chmod 600 "`+p.Folder+`"/data/*/* && for f in "`+p.Folder+`"/data/*/*; do echo lost > "$f"; done;; esac
`), 0o700))
	_, err := bad.Make(t.Context(), p)
	wants(t, "a disk that loses files", err, ErrDamaged)

	p = newPlace(t, s)
	s.acasad = func(_ context.Context, _ io.Reader, out io.Writer, args ...string) error {
		if args[0] == "--send-copy" {
			_, err := out.Write([]byte("this is no database"))
			return err
		}
		return &platform.Exit{Program: "acasad", Code: 1, Problem: "not a database"}
	}
	if _, err := s.Make(t.Context(), p); err == nil {
		t.Error("a database that doesn't open counts as a backup")
	}
	nothingLeft(t, s)
}
