package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/acasaorg/acasa/internal/backup"
	"github.com/acasaorg/acasa/internal/backup/report"
	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/installer"
	"github.com/acasaorg/acasa/internal/platform"
	"github.com/acasaorg/acasa/internal/release"
)

// backups is one run of "acasa backup".
type backups struct {
	server   *backup.Server
	sameDisk func(a, b string) bool
	in       *bufio.Reader
	out      io.Writer
	begin    func(ctx context.Context) (restoring, error)
	patience time.Duration // with the last question of a restore
	watch    time.Duration // the apps that come back
	screen   bool          // somebody looks at it, and it can be cleared
}

func runBackup(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}
	what, rest := args[0], args[1:] //nolint:gosec // it has one, see above
	flags := flag.NewFlagSet("backup "+what, flag.ContinueOnError)
	flags.SetOutput(stderr)
	folder := ""
	if what == "setup" {
		flags.StringVar(&folder, "folder", "", "where the backups go, such as /mnt/backup/acasa")
	}
	if err := flags.Parse(rest); err != nil || flags.NArg() > 0 {
		return errUsage
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("this needs root. Use: sudo acasa backup %s", what)
	}
	b, err := newBackupsOf(release.At("/"), stdout)
	if err != nil {
		return err
	}
	return b.do(ctx, what, folder)
}

func newBackupsOf(paths release.Paths, stdout io.Writer) (*backups, error) {
	if _, err := os.Stat(paths.Hostd); errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("acasa isn't installed on this server")
	}
	info, err := os.Stdout.Stat()
	return &backups{
		begin:    func(ctx context.Context) (restoring, error) { return installer.BeginRestore(ctx, stdout) },
		server:   backup.New(paths, filepath.Join(paths.Current, "bin"), brand.Version()),
		sameDisk: platform.SameDisk, patience: 10 * time.Minute, watch: 15 * time.Minute, in: bufio.NewReader(os.Stdin), out: stdout,
		screen: err == nil && info.Mode()&fs.ModeCharDevice != 0,
	}, nil
}

// restoring is installer.Restore, except in a test.
type restoring interface {
	ID() string
	Database() string
	Plan(restored []string, before *release.Before) installer.Admins
	Run(ctx context.Context, admins installer.Admins, tell func(code string)) error
	Close() error
}

func (b *backups) do(ctx context.Context, what, folder string) error {
	switch what {
	case "setup":
		if folder == "" {
			return errUsage
		}
		return b.setup(ctx, folder)
	case "run":
		return b.run(ctx)
	case "status":
		return b.status(time.Now())
	case "key":
		return b.key()
	}
	return errUsage
}

func (b *backups) say(format string, args ...any) { _, _ = fmt.Fprintf(b.out, format+"\n", args...) }

// ask returns one line. The end of the input is an answer that fits nothing.
func (b *backups) ask(ctx context.Context, question string) (string, error) {
	_, _ = fmt.Fprint(b.out, question+" ")
	type line struct {
		text string
		err  error
	}
	got := make(chan line, 1)
	go func() {
		text, err := b.in.ReadString('\n')
		got <- line{strings.TrimSpace(text), err}
	}()
	select {
	case <-ctx.Done(): // Ctrl+C. Nobody waits for the line any more
		return "", ctx.Err()
	case l := <-got:
		if l.err != nil && l.text == "" {
			return "", errors.New("there was no answer, so nothing has changed")
		}
		return l.text, nil
	}
}

var errUnchanged = errors.New("nothing has changed")

func (b *backups) agrees(ctx context.Context, question string) error {
	answer, err := b.ask(ctx, question+" Type yes to go on:")
	if err == nil && !strings.EqualFold(answer, "yes") {
		err = errUnchanged
	}
	return err
}

func (b *backups) setup(ctx context.Context, folder string) error {
	before, err := b.server.Place()
	isSetUp := err == nil
	if err != nil && !errors.Is(err, backup.ErrNotSetUp) {
		return err
	}
	if isSetUp && before.Folder == folder {
		return errors.New("backups go to this folder already. Use: sudo acasa backup status")
	}
	if err := makeFolder(folder); err != nil {
		return err
	}
	empty, err := b.server.Usable(folder)
	if err != nil {
		return err
	}
	if b.sameDisk(folder, b.server.Paths.Home) {
		b.say("This folder is on the same disk as acasa. When that disk breaks, the backups are lost with it.\nIf you meant another disk, it isn't connected right now.")
		if err := b.agrees(ctx, "Use this folder anyway?"); err != nil {
			return err
		}
	}
	if isSetUp {
		b.say("Until now, backups went to %s. They stay there, and \"sudo acasa backup key\" still shows their key.", before.Folder)
		if err := b.agrees(ctx, "Use the new folder from now on?"); err != nil {
			return err
		}
	}
	var place backup.Place
	if empty {
		place, err = b.create(ctx, folder)
	} else {
		place, err = b.connect(ctx, folder)
	}
	if err != nil {
		return err
	}
	if err := b.server.Use(place); err != nil {
		return err
	}
	b.say("Making the first backup and testing it")
	if err := b.run(ctx); err != nil {
		return fmt.Errorf("the folder is set up, but the first backup didn't work: %w", err)
	}
	b.say("From now on, acasa does this every night. The folder has to be there then.")
	return nil
}

// makeFolder makes only the last part of the path. If more is missing, it is
// probably the disk.
func makeFolder(folder string) error {
	if !filepath.IsAbs(folder) {
		return nil // Usable says what is wrong
	}
	if err := os.Mkdir(folder, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s doesn't exist. Is the disk connected?", filepath.Dir(folder))
		}
		return err
	}
	return nil
}

// create makes a new recovery key, and nothing else before it is on paper.
func (b *backups) create(ctx context.Context, folder string) (backup.Place, error) {
	key := backup.NewKey()
	b.say("This is your recovery key:\n\n  %s\n\nWrite it down and keep it away from this server. If you lose the server and this key,\nnobody can read your backups. We can't either.\n", key.Reveal())
	if _, err := b.ask(ctx, "Press Enter when you have written it down."); err != nil && ctx.Err() != nil {
		return backup.Place{}, err
	}
	if b.screen {
		_, _ = fmt.Fprint(b.out, "\x1b[2J\x1b[3J\x1b[H") // also what was scrolled away
	}
	groups := strings.Split(key.Reveal(), "-")
	first := pick(len(groups))
	second := (first + 1 + pick(len(groups)-1)) % len(groups)
	for _, n := range []int{first, second} {
		if err := b.hasGroup(ctx, n+1, groups[n]); err != nil {
			return backup.Place{}, err
		}
	}
	return b.server.Create(ctx, folder, key)
}

func pick(n int) int {
	i, _ := rand.Int(rand.Reader, big.NewInt(int64(n))) // never fails
	return int(i.Int64())
}

const tries = 3

func (b *backups) hasGroup(ctx context.Context, n int, want string) error {
	for range tries {
		got, err := b.ask(ctx, fmt.Sprintf("Type group %d of the key:", n))
		if err != nil {
			return err
		}
		if strings.EqualFold(got, want) {
			return nil
		}
		b.say("That isn't group %d.", n)
	}
	return errors.New("nothing has changed. Start again, and you get a new key")
}

func (b *backups) connect(ctx context.Context, folder string) (backup.Place, error) {
	b.say("There is something in this folder already. If these are backups of acasa, they go on with their own recovery key.")
	for range tries {
		text, err := b.ask(ctx, "Recovery key:")
		if err != nil {
			return backup.Place{}, err
		}
		key, err := backup.ParseKey(text)
		if err != nil {
			b.say("%v", err)
			continue
		}
		place, err := b.server.Connect(ctx, folder, key)
		if !errors.Is(err, backup.ErrWrongKey) {
			return place, err
		}
		b.say("%v", err)
	}
	return backup.Place{}, errors.New("nothing has changed")
}

func (b *backups) run(ctx context.Context) error {
	good, err := b.server.Run(ctx)
	if good.Snapshot != "" {
		b.say("This backup was read back and is good: %s, %s", good.Snapshot[:8], when(good.Set.MadeAt))
	}
	return err
}

func (b *backups) status(now time.Time) error {
	place, err := b.server.Place()
	if err != nil {
		return err
	}
	r, err := report.Load(b.server.Paths.Hostd)
	if err != nil {
		return err
	}
	if r == nil {
		return errors.New("there is no report about the backups. Use: sudo acasa backup run")
	}
	b.say("Folder:           %s", place.Folder)
	if b.sameDisk(place.Folder, b.server.Paths.Home) {
		b.say("                  It is on the same disk as acasa, or its own disk isn't connected.")
	}
	b.say("Good backups:     %d", r.Good)
	if r.LastGood.IsZero() {
		b.say("Last good backup: none yet")
	} else {
		b.say("Last good backup: %s", when(r.LastGood))
	}
	if r.Problem == report.Apps {
		names := strings.Join(r.MissingApps, ", ")
		if names == "*" {
			names = "all of them, because acasa-hostd didn't answer"
		}
		return fmt.Errorf("since %s, backups are good but without some apps: %s. This says why: journalctl -u acasa-backup", when(r.Since), names)
	}
	if r.Problem != "" {
		return fmt.Errorf("backups haven't worked since %s: %s", when(r.Since), reasons[r.Problem])
	}
	if r.IsLate(now) {
		return errors.New("there has been no good backup for two days. This says more: systemctl status acasa-backup.timer acasa-backup.service")
	}
	return nil
}

var reasons = map[report.Problem]string{
	report.Missing:  "the folder is empty or gone. Is the disk connected?",
	report.Full:     "the disk of the backups or the one of this server is full",
	report.Damaged:  "something in the folder is damaged. Use another folder soon, and keep this one",
	report.WrongKey: "the folder has other backups than the ones of this server",
	report.Other:    "this says why: journalctl -u acasa-backup",
}

func when(t time.Time) string { return t.Local().Format("2 January 2006, 15:04") }

func (b *backups) key() error {
	place, err := b.server.Place()
	if err != nil {
		return err
	}
	earlier, err := b.server.Earlier()
	if err != nil {
		return err
	}
	b.say("%s\n  for the backups in %s", place.Key.Reveal(), place.Folder)
	for _, p := range earlier {
		b.say("%s\n  for the earlier backups in %s", p.Key.Reveal(), p.Folder)
	}
	return nil
}
