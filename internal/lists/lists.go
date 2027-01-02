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

	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/release"
)

// Folder is where systemd gives the program a place of its own. Only root and the
// program itself get through the folder above it.
const Folder = "/var/cache/private/acasa-lists"

// Ask is the file in the folder of acasa-hostd that asks for a new look, because
// acasa-hostd can't start units. systemd watches it.
const Ask = "look-for-lists"

// The lists, and the most that each may have.
var (
	Versions = List{file: "release.json", most: channel.MaxFile}
	Apps     = List{file: "apps.json", most: 512 << 10}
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
	return errors.Join(
		Versions.fetch(ctx, from, name+"/release.json", folder),
		Apps.fetch(ctx, from, "apps/index.json", folder),
	)
}

func (l List) fetch(ctx context.Context, from channel.Source, name, folder string) error {
	text, err := from.Small(ctx, name, l.most)
	if err == nil && (len(text) == 0 || int64(len(text)) > l.most) {
		err = errors.New("it is empty or too large")
	}
	if err == nil {
		err = release.WriteFile(filepath.Join(folder, l.file), text, 0o600)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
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
