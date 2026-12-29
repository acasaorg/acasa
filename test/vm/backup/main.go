// Command backup lets the VM tests use internal/backup, which has no command of
// its own yet. It isn't part of a release.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/acasaorg/acasa/internal/backup"
	"github.com/acasaorg/acasa/internal/platform"
	"github.com/acasaorg/acasa/internal/release"
)

const placeFile = "/root/place.json"

// place is backup.Place with a key that can be read.
type place struct{ Folder, ID, Key string }

func main() {
	run := run
	if len(os.Args) > 1 && os.Args[1] == "--repo" {
		run = pretendToBeRestic
	}
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	paths := release.At("/")
	s := backup.New(paths, paths.Current+"/bin", "test")
	s.Restic = "/usr/local/bin/acasa-restic"
	say := json.NewEncoder(os.Stdout)

	if len(args) == 2 && args[0] == "create" {
		p, err := s.Create(ctx, args[1], backup.NewKey())
		if err != nil {
			return err
		}
		text, err := json.Marshal(place{p.Folder, p.ID, p.Key.Reveal()})
		return errors.Join(err, os.WriteFile(placeFile, text, 0o600))
	}

	text, err := os.ReadFile(placeFile)
	if err != nil {
		return err
	}
	var saved place
	if err := json.Unmarshal(text, &saved); err != nil {
		return err
	}
	key, err := backup.ParseKey(saved.Key)
	if err != nil {
		return err
	}
	p := backup.Place{Folder: saved.Folder, ID: saved.ID, Key: key}
	switch strings.Join(args[:1], "") {
	case "make":
		good, err := s.Make(ctx, p)
		if err != nil {
			return err
		}
		fmt.Println(good.Snapshot)
		return nil
	case "check": // everything in the folder, and each backup in the list
		if err := s.CheckAll(ctx, p); err != nil {
			return err
		}
		entries, err := s.List(ctx, p)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if _, err := s.Test(ctx, p, e.Snapshot); err != nil {
				return fmt.Errorf("%s: %w", e.Snapshot, err)
			}
			fmt.Println(e.Snapshot)
		}
		return nil
	case "fetch":
		good, err := s.Fetch(ctx, p, args[1], args[2])
		if err != nil {
			return err
		}
		return say.Encode(good.Accounts)
	case "limits":
		self, err := os.Executable()
		if err != nil {
			return err
		}
		return platform.Restic{
			Program: self, Repository: p.Folder, Write: args[1] == "write", Files: "/etc",
			Root: paths.Home + "/backup/root", Key: "KEY", Out: os.Stdout,
		}.Run(ctx)
	}
	return errors.New("what?")
}

// pretendToBeRestic runs in the unit of restic, and says what it can do there.
func pretendToBeRestic(ctx context.Context, _ []string) error {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(status)) {
		for _, name := range []string{"Uid:", "CapEff:", "CapBnd:", "NoNewPrivs:"} {
			if strings.HasPrefix(line, name) {
				fmt.Println(strings.Join(strings.Fields(line)[:2], " "))
			}
		}
	}
	for _, path := range []string{"/var/lib/acasa", "/etc", "/root", "/home", "/repository", "/files/hostname"} {
		// systemd makes some empty folders, such as /etc. Only what is in them counts.
		info, err := os.Stat(path)
		if err == nil && info.IsDir() {
			var inside []os.DirEntry
			inside, _ = os.ReadDir(path)
			fmt.Println("sees", path, len(inside) > 0)
			continue
		}
		fmt.Println("sees", path, err == nil)
	}
	for _, folder := range []string{"/", "/usr", "/etc", "/root", "/files", "/repository"} {
		err := os.WriteFile(folder+"/probe", nil, 0o600)
		_ = os.Remove(folder + "/probe")
		fmt.Println("writes", folder, err == nil)
	}
	_, err = (&net.Dialer{}).DialContext(ctx, "tcp", "127.0.0.1:80")
	fmt.Println("network", err == nil)
	key := make([]byte, 10)
	n, _ := os.Stdin.Read(key)
	fmt.Println("input", string(key[:n]))
	return nil
}
