package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/acasaorg/acasa/internal/backup"
	"github.com/acasaorg/acasa/internal/backup/dbcopy"
	"github.com/acasaorg/acasa/internal/installer"
	"github.com/acasaorg/acasa/internal/release"
)

func runRestore(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("restore", flag.ContinueOnError)
	flags.SetOutput(stderr)
	folder := flags.String("folder", "", "the folder with the backups, such as /mnt/backup/acasa. Without it, the one that is set up")
	undo := flags.Bool("undo", false, "bring back the data from before the last restore")
	if err := flags.Parse(args); err != nil || flags.NArg() > 0 || *undo && *folder != "" {
		return errUsage
	}
	if os.Geteuid() != 0 {
		return errors.New("this needs root. Use: sudo acasa restore")
	}
	b, err := newBackupsOf(release.At("/"), stdout)
	if err != nil {
		return err
	}
	if *undo {
		return b.undo(ctx)
	}
	return b.restore(ctx, *folder)
}

func (b *backups) restore(ctx context.Context, folder string) error {
	place, err := b.server.Place()
	isSetUp := err == nil
	set := place.Folder
	another := folder != "" && (!isSetUp || folder != set)
	if another {
		place, err = b.connect(ctx, folder)
	} else if errors.Is(err, backup.ErrNotSetUp) {
		return errors.New("this server has no backups yet. To restore the ones of another server, use: sudo acasa restore --folder <folder>")
	}
	if err != nil {
		return err
	}
	snapshot, err := b.choose(ctx, place)
	if err != nil {
		return err
	}
	note := ""
	switch {
	case another && isSetUp:
		note = fmt.Sprintf("  From then on, backups go to %s, and not to %s any more.\n", folder, set)
	case another:
		note = fmt.Sprintf("  From then on, acasa makes its own backups in %s every night.\n", folder)
	}
	return b.replace(ctx, nil, note, func(to string) ([]dbcopy.Account, error) {
		b.say("Reading the backup. Nothing changes yet")
		good, err := b.server.Fetch(ctx, place, snapshot, to)
		if err == nil {
			b.say("This backup is good. It is from %s, made by acasa %s.", when(good.Set.MadeAt), good.Set.Version)
		}
		return good.Accounts, err
	}, func() error {
		if !another {
			return nil
		}
		if err := b.server.Use(place); err != nil {
			return fmt.Errorf("the data is restored, but its backups don't go to %s yet: %w", folder, err)
		}
		b.say("From now on, acasa makes its own backups in %s every night.", place.Folder)
		return nil
	})
}

func (b *backups) undo(ctx context.Context) error {
	before, err := b.server.Before()
	if err != nil {
		return err
	}
	b.say("This brings back the data that acasa had until the restore on %s.", when(before.Time))
	return b.replace(ctx, &before, "", func(to string) ([]dbcopy.Account, error) { return b.server.Undo(ctx, to) }, func() error { return nil })
}

// shown is how many backups fit on a screen.
const shown = 20

func (b *backups) choose(ctx context.Context, place backup.Place) (snapshot string, err error) {
	entries, err := b.server.List(ctx, place)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return "", errors.New("there is no backup of acasa in this folder")
	}
	slices.SortStableFunc(entries, func(a, b backup.Entry) int { return b.Time.Compare(a.Time) })
	list := func(entries []backup.Entry) {
		for i, e := range entries {
			b.say("%4d  %s", i+1, when(e.Time))
		}
	}
	list(entries[:min(shown, len(entries))])
	question := "Which one? Type its number, or press Enter for the newest:"
	if len(entries) > shown {
		question = fmt.Sprintf("Which one? Type its number, press Enter for the newest, or type all to see all %d:", len(entries))
	}
	for range tries {
		answer, err := b.ask(ctx, question)
		if err != nil {
			return "", err
		}
		if answer == "" {
			return entries[0].Snapshot, nil
		}
		if strings.EqualFold(answer, "all") {
			list(entries)
			continue
		}
		if n, err := strconv.Atoi(answer); err == nil && n >= 1 && n <= len(entries) {
			return entries[n-1].Snapshot, nil
		}
		b.say("There is no backup %q in the list.", answer)
	}
	return "", errors.New("nothing has changed")
}

// replace gets the other data, says what it changes, asks, and lets the updater
// put it in place.
func (b *backups) replace(ctx context.Context, before *release.Before, note string, fetch func(to string) ([]dbcopy.Account, error), worked func() error) (err error) {
	r, err := b.begin(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	accounts, err := fetch(r.Database())
	if err != nil {
		return fmt.Errorf("nothing has changed: %w", err)
	}
	now, nowErr := b.server.Accounts(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	admins := r.Plan(idsOf(accounts), before)
	b.explain(accounts, now, nowErr, admins, note)
	// Nothing else may change acasa until the answer, not even the nightly backup.
	asking, stop := context.WithTimeout(ctx, b.patience)
	defer stop()
	if err := b.agrees(asking, "Replace the data of acasa?"); err != nil {
		if asking.Err() != nil && ctx.Err() == nil {
			return errors.New("there was no answer for too long, so nothing has changed")
		}
		return err
	}
	signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE) // the terminal may go away from here on
	code := ""
	err = r.Run(ctx, admins, func(c string) {
		code = c
		b.say("\nIf the restore works, acasa waits for its owner with this setup code:\n\n  %s\n\nIf you lose it, this makes a new one: sudo acasa admin reset\n", code)
	})
	if err != nil && !errors.Is(err, installer.ErrRestored) {
		if note != "" {
			err = fmt.Errorf("%w\nIf the restore still works, this sets up the backups: sudo acasa backup setup --folder <folder>", err)
		}
		return err
	}
	b.say("acasa has the restored data. To go back within 30 days, use: sudo acasa restore --undo")
	if code != "" {
		b.say("\nOpen acasa in a browser, and enter the setup code %s", code)
		if names := adminsOf(accounts); len(names) > 0 {
			b.say("Then type one of these names with a new password, and you have that account again: %s", strings.Join(names, ", "))
		}
	}
	return errors.Join(err, worked())
}

func (b *backups) explain(accounts, now []dbcopy.Account, nowErr error, admins installer.Admins, note string) {
	b.say("\nWhat changes:")
	if nowErr != nil {
		b.say("  Accounts afterwards: %s. The ones of now can't be read: %v", namesOf(accounts, nil), nowErr)
	} else {
		if names := namesOf(accounts, now); names != "" {
			b.say("  These accounts come back: %s", names)
		}
		if names := namesOf(now, accounts); names != "" {
			b.say("  These accounts disappear: %s", names)
		}
	}
	b.say("  Members have their passwords from that day. Everybody has to sign in again, and phones are paired again.")
	switch admins {
	case installer.Stay:
		b.say("  Admins keep their passwords of today. An admin from the backup who isn't one now can't sign in.")
	case installer.NewCode:
		b.say("  This server has no owner yet. You get a new setup code, and take over your account with it.")
	case installer.Leave:
		b.say("  None of the admins of now is an admin in this data, so NONE OF THEM CAN SIGN IN ANY MORE.\n  You get a setup code, and take over one of the restored admin accounts with it.")
	case installer.Return:
		b.say("  The admins from before the restore come back, with their passwords.")
	}
	b.say("  Apps and people's files stay as they are now.")
	if nowErr != nil {
		b.say("  The data of now is kept for 30 days, but acasa can't read it, so maybe there is no way back to it.")
	} else {
		b.say("  The data of now is kept for 30 days.")
	}
	b.say("%s", note)
}

func idsOf(accounts []dbcopy.Account) (ids []string) {
	for _, a := range accounts {
		if a.Role == "admin" {
			ids = append(ids, a.ID)
		}
	}
	return ids
}

func adminsOf(accounts []dbcopy.Account) (names []string) {
	for _, a := range accounts {
		if a.Role == "admin" {
			names = append(names, strconv.Quote(a.Name)) // a backup can have anything in a name
		}
	}
	return names
}

// namesOf returns who isn't in the other list.
func namesOf(accounts, other []dbcopy.Account) string {
	var names []string
	for _, a := range accounts {
		if !slices.ContainsFunc(other, func(o dbcopy.Account) bool { return o.ID == a.ID }) {
			names = append(names, strconv.Quote(a.Name))
		}
	}
	return strings.Join(names, ", ")
}
