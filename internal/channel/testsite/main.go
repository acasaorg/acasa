// Command testsite makes a website with releases for tests, signed with the test
// key. Without archives, it prints the public half of that key for a build.
//
//	make release TEST_VERSION=v99.0.0 TEST_SITE=http://127.0.0.1:9000
//	go run ./internal/channel/testsite -folder .dev/site -version v99.0.0 .dev/releases/acasa-v99.0.0-linux-amd64.tar.gz
//	go run ./internal/channel/testsite -folder .dev/site -listen 127.0.0.1:9000
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/channel/testsign"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

var processor = regexp.MustCompile(`-linux-([a-z0-9]+)\.tar\.gz$`)

func run() error {
	folder := flag.String("folder", "", "where the website is")
	version := flag.String("version", "", "version of these archives")
	number := flag.Uint64("number", uint64(time.Now().Unix()), "number of the list") //nolint:gosec // after 1970
	days := flag.Int("days", 30, "when the list ends")
	news := flag.String("news", "A version for tests.", "what is new")
	listen := flag.String("listen", "", "show the website at this address")
	flag.Parse()
	if *listen != "" {
		return serve(*listen, *folder)
	}
	if flag.NArg() == 0 {
		fmt.Println(testsign.Public())
		return nil
	}
	name := channel.Of(*version)
	if name == "" || *folder == "" {
		return errors.New("-folder and a -version such as v99.0.0 are required")
	}
	now := time.Now().UTC()
	r := channel.Release{Version: *version, Date: now, Archives: map[string]channel.Archive{}, News: map[string]string{"en": *news}}
	if err := os.MkdirAll(filepath.Join(*folder, *version), 0o750); err != nil {
		return err
	}
	for _, path := range flag.Args() {
		found := processor.FindStringSubmatch(path)
		if found == nil {
			return fmt.Errorf("%s doesn't end like an archive of acasa", path)
		}
		a, err := testsign.Archive(path)
		if err != nil {
			return err
		}
		r.Archives[found[1]] = a
		text, err := os.ReadFile(path) //nolint:gosec // a tool for developers
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(*folder, *version, channel.ArchiveName(*version, found[1])), text, 0o600); err != nil { //nolint:gosec // the same
			return err
		}
	}
	return testsign.Publish(*folder, name, testsign.File(1, channel.List{
		Number: *number, Channel: name, Made: now, Ends: now.Add(time.Duration(*days) * 24 * time.Hour), Releases: []channel.Release{r},
	}))
}
