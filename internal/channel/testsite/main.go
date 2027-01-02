// Command testsite makes a website with releases for tests, signed with the test
// key. Without archives, it prints the public half of that key for a build.
//
//	make release TEST_VERSION=v99.0.0 TEST_SITE=http://127.0.0.1:9000
//	go run ./internal/channel/testsite -folder .dev/site -version v99.0.0 .dev/releases/acasa-v99.0.0-linux-amd64.tar.gz
//	go run ./internal/channel/testsite -folder .dev/site -apps
//	go run ./internal/channel/testsite -folder .dev/site -listen 127.0.0.1:9000
//
// -apps signs two apps of the starter list: Uptime Kuma, and Jellyfin with full
// rights, which every server has to refuse. With -kuma 2.5.12 it is the version before,
// and -kuma 2.5.99 never passes its check.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/acasaorg/acasa/internal/catalogue"
	catsign "github.com/acasaorg/acasa/internal/catalogue/testsign"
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
	apps := flag.Bool("apps", false, "make the signed list of apps")
	kuma := flag.String("kuma", "", "another version of Uptime Kuma")
	flag.Parse()
	if *apps {
		return signApps(*folder, *number, *kuma)
	}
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

// older is the image of Uptime Kuma 2.5.12.
const older = "louislam/uptime-kuma:2.5.12@sha256:8e4b6bef96417ec98a35dc103c99cc64fc229a01e584e56d95d9004d2003c02a"

var kumaImage = regexp.MustCompile(`louislam/uptime-kuma:\S+`)

func signApps(folder string, number uint64, kuma string) error {
	if folder == "" {
		return errors.New("-folder is required")
	}
	starter, err := catalogue.LoadStarterBundle()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	index := catalogue.Index{SchemaVersion: 1, Sequence: number, IssuedAt: now, ExpiresAt: now.Add(7 * 24 * time.Hour)}
	for _, a := range starter.Apps {
		compose := a.ComposeYAML
		switch a.App.ID {
		case "uptime-kuma":
			switch kuma {
			case "", a.App.Version:
			case "2.5.12":
				a.App.Version, compose = kuma, kumaImage.ReplaceAllString(compose, older)
			case "2.5.99":
				a.App.Version, a.App.HealthCheck.Path = kuma, "/upload/broken" // it answers that with 404
			default:
				return errors.New("-kuma knows only 2.5.12 and 2.5.99")
			}
		case "jellyfin":
			compose = strings.Replace(compose, "    image:", "    privileged: true\n    image:", 1)
		default:
			continue
		}
		version := a.App.Version
		if strings.Count(version, ".") == 1 { // Jellyfin has two numbers, and the list wants three
			version += ".0"
		}
		m := catalogue.AppManifest{
			ID: a.App.ID, Name: a.App.Name, Description: a.App.Description, Category: a.App.Category, Version: version,
			Source: a.App.Source, Maintainers: a.App.Maintainers, Web: a.App.Web, Ports: a.App.Ports, HealthCheck: a.App.HealthCheck,
			Data: a.App.Data, MinimumMemoryMB: a.App.MinimumMemoryMB, GPU: a.App.GPU, NetworkIdentity: a.App.NetworkIdentity,
		}
		manifest, err := json.Marshal(m)
		if err != nil {
			return err
		}
		to := filepath.Join(folder, "apps", m.ID, m.Version)
		if err := os.MkdirAll(to, 0o750); err != nil {
			return err
		}
		if err := errors.Join(
			os.WriteFile(filepath.Join(to, "manifest.json"), manifest, 0o600),
			os.WriteFile(filepath.Join(to, "compose.yaml"), []byte(compose), 0o600),
		); err != nil {
			return err
		}
		index.Apps = append(index.Apps, catalogue.AppIndexEntry{ID: m.ID, Versions: []catalogue.ReleaseEntry{{
			Version: m.Version, ManifestSHA256: sum(manifest), ComposeSHA256: sum([]byte(compose)), RolloutStage: catalogue.StageFull, ReleasedAt: now,
		}}})
	}
	signed, err := catsign.SignIndexJSON(index)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(folder, "apps", "index.json"), signed, 0o600)
}

func sum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}
