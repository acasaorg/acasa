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
	"time"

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
	good := backup.Good{}
	var back []backup.App
	err = b.replace(ctx, change{
		note: note,
		fetch: func(to string) (_ []dbcopy.Account, err error) {
			b.say("Reading the backup. Nothing changes yet")
			if good, err = b.server.Fetch(ctx, place, snapshot, to); err != nil {
				return nil, err
			}
			b.say("This backup is good. It is from %s, made by acasa %s.", when(good.Set.MadeAt), good.Set.Version)
			return good.Accounts, nil
		},
		apps: func() (text string, err error) {
			var here []backup.App
			back, here, err = b.server.Returning(good.Set)
			return appsText(back, here, good.Set.Missing()), err
		},
		bring: func(ctx context.Context, id string) error {
			if len(back) == 0 {
				return nil
			}
			b.say("Unpacking the apps")
			refused, err := b.server.BringApps(ctx, place, good, back, id)
			if err != nil || len(refused) == 0 {
				return err
			}
			b.say("\nThese apps can't come back:")
			for _, r := range refused {
				b.say("  %s", r)
				back = slices.DeleteFunc(back, func(a backup.App) bool { return a.ID == r.App })
			}
			return b.agrees(ctx, "Go on without them?")
		},
		worked: func() error {
			if !another {
				return nil
			}
			if err := b.server.Use(place); err != nil {
				return fmt.Errorf("the data is restored, but its backups don't go to %s yet: %w", folder, err)
			}
			b.say("From now on, acasa makes its own backups in %s every night.", place.Folder)
			return nil
		},
	})
	if err != nil && !errors.Is(err, installer.ErrRestored) {
		return err
	}
	b.follow(ctx, back)
	return err
}

func appsText(back, here, missing []backup.App) string {
	text := ""
	list := func(title string, apps []backup.App, what func(backup.App) string) {
		if len(apps) == 0 {
			return
		}
		var all []string
		for _, a := range apps {
			all = append(all, what(a))
		}
		text += "  " + title + " " + strings.Join(all, ", ") + "\n"
	}
	list("These apps come back with their data from that day:", back, func(a backup.App) string { return a.ID + " " + a.Version })
	list("These apps are on this server already, and stay as they are:", here, func(a backup.App) string { return a.ID })
	if slices.ContainsFunc(missing, func(a backup.App) bool { return !a.IsNamed() }) {
		return text + "  THE BACKUP HAS NO APPS, because acasa-hostd didn't answer then. An older one may have them.\n"
	}
	list("THESE APPS AREN'T IN THIS BACKUP, and don't come back:", missing, func(a backup.App) string { return a.ID + " (" + a.Missing + ")" })
	return text
}

// follow says how the apps come back. acasa-hostd does that by itself, so this command
// may end at any time.
func (b *backups) follow(ctx context.Context, back []backup.App) {
	if len(back) == 0 {
		return
	}
	b.say("\nNow the apps come back. This downloads them again, and also goes on without this command.")
	ctx, stop := context.WithTimeout(ctx, b.watch)
	defer stop()
	left, toldDocker := slices.Clone(back), false
	for {
		now, docker, err := b.server.Look(ctx)
		if err == nil {
			left = slices.DeleteFunc(left, func(a backup.App) bool {
				how, known := now[a.ID]
				switch {
				case known && how == "":
					return false
				case how == backup.Runs:
					b.say("  %s is back and runs", a.ID)
				case how == backup.Stands && a.State == backup.AppRuns:
					b.say("  %s is back with its data, but doesn't run. The store says more", a.ID)
				case how == backup.Stands:
					b.say("  %s is back", a.ID)
				default:
					b.say("  %s didn't come back. This says why: journalctl -u acasa-hostd", a.ID)
				}
				return true
			})
			if !docker && len(left) > 0 && !toldDocker {
				toldDocker = true
				b.say("  Docker doesn't answer. Install or start it, and the apps come back by themselves.")
			}
		}
		if len(left) == 0 {
			return
		}
		select {
		case <-ctx.Done():
			b.say("  Some apps still wait. The store shows when they are back.")
			return
		case <-time.After(min(2*time.Second, b.watch/4)):
		}
	}
}

func (b *backups) undo(ctx context.Context) error {
	before, err := b.server.Before()
	if err != nil {
		return err
	}
	b.say("This brings back the data that acasa had until the restore on %s.", when(before.Time))
	return b.replace(ctx, change{
		before: &before,
		fetch:  func(to string) ([]dbcopy.Account, error) { return b.server.Undo(ctx, to) },
		apps: func() (string, error) {
			return "  Apps stay as they are now, also the ones that came with the restore. Who may use them is as it was before.\n", nil
		},
		bring:  func(context.Context, string) error { return nil },
		worked: func() error { return nil },
	})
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

// change is what a restore and its undo do differently.
type change struct {
	before *release.Before
	note   string
	fetch  func(to string) ([]dbcopy.Account, error)
	apps   func() (string, error)                     // what the question says about them
	bring  func(ctx context.Context, id string) error // gets them ready, after the answer
	worked func() error
}

// replace gets the other data, says what it changes, asks, and lets the updater
// put it in place.
func (b *backups) replace(ctx context.Context, c change) (err error) {
	r, err := b.begin(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	if err := b.server.MayRestore(); err != nil {
		return fmt.Errorf("nothing has changed: %w", err)
	}
	accounts, err := c.fetch(r.Database())
	if err != nil {
		return fmt.Errorf("nothing has changed: %w", err)
	}
	apps, err := c.apps()
	if err != nil {
		return fmt.Errorf("nothing has changed: %w", err)
	}
	now, nowErr := b.server.Accounts(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	admins := r.Plan(idsOf(accounts), c.before)
	b.explain(accounts, now, nowErr, admins, apps+"  People's files stay as they are now.\n", c.note)
	// Nothing else may change acasa until the answer, not even the nightly backup.
	asking, stop := context.WithTimeout(ctx, b.patience)
	defer stop()
	if err := b.agrees(asking, "Replace the data of acasa?"); err != nil {
		if asking.Err() != nil && ctx.Err() == nil {
			return errors.New("there was no answer for too long, so nothing has changed")
		}
		return err
	}
	if err := c.bring(ctx, r.ID()); errors.Is(err, errUnchanged) {
		return err
	} else if err != nil {
		return fmt.Errorf("nothing has changed: %w", err)
	}
	signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE) // the terminal may go away from here on
	code := ""
	err = r.Run(ctx, admins, func(c string) {
		code = c
		b.say("\nIf the restore works, acasa waits for its owner with this setup code:\n\n  %s\n\nIf you lose it, this makes a new one: sudo acasa admin reset\n", code)
	})
	if err != nil && !errors.Is(err, installer.ErrRestored) {
		if c.note != "" {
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
	return errors.Join(err, c.worked())
}

func (b *backups) explain(accounts, now []dbcopy.Account, nowErr error, admins installer.Admins, apps, note string) {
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
	_, _ = io.WriteString(b.out, apps)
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
