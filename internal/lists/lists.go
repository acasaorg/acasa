// Package lists has the two lists that decide what gets onto a server: the
// versions of acasa, and the apps. A program without rights loads them from our
// GitHub, and acasa-hostd reads them from its folder. So nobody who takes over
// acasad can invent one. docs/design/2027-01-02-first-private-release.md has the
// reasons.
package lists

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/release"
)

// Folder is where systemd gives the program a place of its own. Only root and the
// program itself get through the folder above it.
const Folder = "/var/cache/private/acasa-lists"

// Oldest is how long a list counts without an answer from GitHub. After that,
// somebody may be hiding a fix.
const Oldest = 7 * 24 * time.Hour

// Ask is the file in the folder of acasa-hostd that asks for a new look, because
// acasa-hostd can't start units. systemd watches it.
const Ask = "look-for-lists"

// The lists, and the most that each may have.
var (
	Versions = List{file: "release.json", most: channel.MaxFile}
	Apps     = List{file: "apps.json", most: catalogue.MaxIndexBytes}
)

// List is one of them.
type List struct {
	file string
	most int64
}

// Fetch loads both lists for a channel. One that can't be loaded leaves the old
// one as it is, and doesn't stop the other. Nobody has checked what is in them.
func Fetch(ctx context.Context, from channel.Source, name, folder string) error {
	if err := release.RemoveNewFiles(folder); err != nil {
		return err
	}
	if err := release.WriteFile(filepath.Join(folder, beganFile), nil, 0o600); err != nil {
		return err
	}
	return errors.Join(
		Versions.fetch(ctx, from, name+"/release.json", folder),
		Apps.fetch(ctx, from, "apps/index.json", folder),
		release.WriteFile(filepath.Join(folder, lookedFile), nil, 0o600),
	)
}

// The time of these files says when the last look began and when it ended, also
// when it has brought nothing.
const (
	beganFile  = "began"
	lookedFile = "looked"
)

// Began says when the last look began. A list that is older wasn't loaded then.
func Began(folder string) time.Time { return changed(folder, beganFile) }

// Looked says when the last look ended.
func Looked(folder string) time.Time { return changed(folder, lookedFile) }

func changed(folder, name string) time.Time {
	info, err := os.Lstat(filepath.Join(folder, name))
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

func (l List) fetch(ctx context.Context, from channel.Source, name, folder string) error {
	text, err := from.Small(ctx, name, l.most)
	if err == nil && (len(text) == 0 || int64(len(text)) > l.most) {
		err = errors.New("it is empty or too large")
	}
	if err == nil {
		err = l.Put(folder, text)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// Put replaces a list. Tests use it too.
func (l List) Put(folder string, text []byte) error {
	return release.WriteFile(filepath.Join(folder, l.file), text, 0o600)
}

// Read returns a list, and when it was loaded. Whoever takes over the program that
// loads them can put anything in the folder, so a link, a pipe or a file that is
// too large counts as an error and never holds up acasa-hostd.
func (l List) Read(folder string) (text []byte, loaded time.Time, err error) {
	f, err := os.OpenFile(filepath.Join(folder, l.file), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0) //nolint:gosec // the reason is above
	if err != nil {
		return nil, loaded, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, loaded, err
	}
	if !info.Mode().IsRegular() {
		return nil, loaded, fmt.Errorf("%s is not a normal file", l.file)
	}
	text, err = io.ReadAll(io.LimitReader(f, l.most+1))
	if err != nil {
		return nil, loaded, err
	}
	if len(text) == 0 || int64(len(text)) > l.most {
		return nil, loaded, fmt.Errorf("%s is empty or too large", l.file)
	}
	return text, info.ModTime(), nil
}
