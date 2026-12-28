// Command acasa-updater replaces the other programs during an update, and brings
// them back when the new version fails. It is tiny on purpose: it uses only the
// standard library, golang.org/x/sys and three small packages of acasa.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/platform"
	"github.com/acasaorg/acasa/internal/release"
	"github.com/acasaorg/acasa/internal/updates"
)

const usage = `usage: acasa-updater run|recover|version

systemd starts it. To update acasa, use: sudo acasa update <archive>
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	u := updates.Updater{Paths: release.At("/"), System: linux{}, Now: time.Now, Reserve: updates.Reserve}
	action := ""
	if len(args) == 1 {
		action = args[0]
	}
	var err error
	switch action {
	case "version":
		_, _ = fmt.Fprintln(stdout, "acasa-updater", brand.Version())
	case "run", "recover":
		if os.Geteuid() != 0 {
			err = errors.New("acasa-updater needs root")
		} else if action == "run" {
			err = u.Run(ctx)
		} else {
			err = u.Recover(ctx)
		}
	default:
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

// linux is a real server.
type linux struct{}

const (
	startTime = 5 * time.Minute  // systemd gives up earlier, see TimeoutStartSec in the units
	copyTime  = 10 * time.Minute // acasa.db is small, and acasa is stopped meanwhile
	watchTime = 5 * time.Second  // after it has answered
)

func systemctl(ctx context.Context, action string, units []string) error {
	if len(units) == 0 {
		return nil
	}
	return platform.Systemctl(ctx, append([]string{action}, units...)...)
}

func (linux) Stop(ctx context.Context, units ...string) error { return systemctl(ctx, "stop", units) }

func (linux) Start(ctx context.Context, units ...string) error {
	ctx, stop := context.WithTimeout(ctx, startTime)
	defer stop()
	if len(units) == 0 {
		return nil
	}
	return platform.Start(ctx, release.SocketUnit, append([]string{"start"}, units...)...)
}

func (linux) Enable(ctx context.Context, units ...string) error {
	return systemctl(ctx, "enable", units)
}

func (linux) Disable(ctx context.Context, units ...string) error {
	return systemctl(ctx, "disable", units)
}

func (linux) Reload(ctx context.Context) error { return platform.Systemctl(ctx, "daemon-reload") }

func (linux) StartLater(ctx context.Context, units ...string) error {
	return platform.Systemctl(ctx, append([]string{"start", "--no-block"}, units...)...)
}

func (linux) Version(ctx context.Context, program string) (string, error) {
	return platform.Version(ctx, program)
}

func (linux) State(ctx context.Context, port int) (string, error) {
	return updates.Check{Get: get}.State(ctx, port)
}

func (linux) CopyDatabase(ctx context.Context, acasad, database, to string) error {
	ctx, stop := context.WithTimeout(ctx, copyTime)
	defer stop()
	return platform.RunAs(ctx, release.Account, acasad, "--database", database, "--copy-database", to)
}

func (linux) Works(ctx context.Context, version, state string, port int, units []string) error {
	return updates.Check{Get: get, Start: platform.Running, Fails: platform.Fails, For: watchTime}.Works(ctx, version, state, port, units)
}

func get(ctx context.Context, url string, to any) error {
	ctx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}} // and no proxy
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return errors.New(res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(to)
}
