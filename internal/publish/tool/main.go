// Command tool publishes a version of acasa or apps. Only the owner runs it, through
// "make publish", "make publish-apps", "make withdraw" and "make block-app".
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/publish"
)

const (
	branch = "releases"
	onHub  = "acasaorg/acasa"

	appsOnHub = "https://github.com/acasaorg/acasa-apps"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "Nothing more was published:", err)
		stop()
		os.Exit(1) //nolint:gocritic // stop has run
	}
}

func run(ctx context.Context) error {
	version := flag.String("version", "", "publish this version of acasa")
	site := flag.String("site", "", "folder that make install-script has filled")
	from := flag.String("from", "", "oldest version that can become this one")
	withdraw := flag.String("withdraw", "", "nobody should use this version any more")
	apps := flag.String("apps", "", "publish these apps, with spaces between them")
	block := flag.String("block", "", "no server should use this version of an app, such as uptime-kuma@2.5.13")
	reason := flag.String("reason", "", "why it is blocked, for the people who have the app")
	bundle := flag.String("bundle", "", "file with all apps, which acasa-apps makes")
	flag.Parse()

	// An agent or a script has no terminal, so it can't publish by mistake.
	if in, err := os.Stdin.Stat(); err != nil || in.Mode()&os.ModeCharDevice == 0 {
		return errors.New("only the owner publishes, in a terminal")
	}
	work, err := os.MkdirTemp("", "acasa-publish-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	j := job{folder: filepath.Join(work, branch), in: bufio.NewReader(os.Stdin), out: os.Stdout, upload: func(context.Context) error { return nil }}
	now := time.Now().UTC().Truncate(time.Second)
	switch {
	case *version != "":
		return publishVersion(ctx, j, *version, *site, *from, now)
	case *withdraw != "":
		j.repository, j.word, j.message = "https://github.com/"+onHub, *withdraw, "Withdraw "+*withdraw
		return j.do(ctx, func() error {
			if err := publish.Withdraw(j.folder, *withdraw, now); err != nil {
				return err
			}
			return publish.Script(j.folder)
		})
	case *block != "":
		id, version, _ := strings.Cut(*block, "@")
		j.repository, j.word, j.message = appsOnHub, *block, "Block "+*block
		return j.do(ctx, func() error { return publish.Block(j.folder, id, version, *reason, now) })
	case *apps != "":
		text, err := os.ReadFile(*bundle)
		if err != nil {
			return err
		}
		all, err := catalogue.ParseStoreBundle(text)
		if err != nil {
			return err
		}
		j.repository, j.word, j.message = appsOnHub, "publish", "Publish "+*apps
		return j.do(ctx, func() error { return publish.Apps(j.folder, all, strings.Fields(*apps), now) })
	}
	return errors.New("use make publish, make publish-apps, make withdraw or make block-app")
}

func publishVersion(ctx context.Context, j job, version, site, from string, now time.Time) error {
	archives, err := publish.Archives(filepath.Join(site, version), version)
	if err != nil {
		return err
	}
	news, err := publish.News(filepath.Join("docs", "news", version))
	if err != nil {
		return err
	}
	j.repository, j.word, j.message = "https://github.com/"+onHub, version, "Publish "+version
	j.upload = func(ctx context.Context) error {
		return upload(ctx, filepath.Join(site, version), version, news["en"], archives)
	}
	return j.do(ctx, func() error {
		script, err := os.ReadFile(filepath.Join(site, "install.sh")) //nolint:gosec // a tool for the owner
		if err != nil {
			return err
		}
		if err := publish.Version(j.folder, channel.Release{Version: version, From: from, Date: now, Archives: archives, News: news}); err != nil {
			return err
		}
		keep := filepath.Join(j.folder, publish.ScriptOf(version))
		if err := errors.Join(os.MkdirAll(filepath.Dir(keep), 0o750), os.WriteFile(keep, script, 0o600)); err != nil { //nolint:gosec // our own folder
			return err
		}
		return publish.Script(j.folder)
	})
}

// upload makes the release on GitHub. One that is there from an interrupted try
// counts only with the same files.
func upload(ctx context.Context, folder, version, news string, archives map[string]channel.Archive) error {
	if _, err := output(ctx, "", "gh", "release", "view", version, "--repo", onHub, "--json", "tagName"); err != nil {
		args := []string{"release", "create", version, "--repo", onHub, "--verify-tag", "--title", version, "--notes", news}
		if channel.Of(version) != "stable" {
			args = append(args, "--prerelease")
		}
		for processor := range archives {
			args = append(args, filepath.Join(folder, channel.ArchiveName(version, processor)))
		}
		if _, err := output(ctx, "", "gh", args...); err != nil {
			return err
		}
	}
	text, err := output(ctx, "", "gh", "release", "view", version, "--repo", onHub, "--json", "isDraft,assets")
	if err != nil {
		return err
	}
	return same(text, version, archives)
}

// same says whether GitHub has exactly these archives, and shows them to everybody.
func same(text []byte, version string, archives map[string]channel.Archive) error {
	var has struct {
		IsDraft bool
		Assets  []struct{ Name, Digest string }
	}
	if err := json.Unmarshal(text, &has); err != nil {
		return err
	}
	digests := map[string]string{}
	for _, a := range has.Assets {
		digests[a.Name] = a.Digest
	}
	for processor, a := range archives {
		if digests[channel.ArchiveName(version, processor)] != "sha256:"+a.SHA256 {
			return fmt.Errorf("the release on GitHub has another archive for %s. Delete that release if no list has it, and start again", processor)
		}
	}
	if has.IsDraft {
		return errors.New("the release on GitHub is still a draft. Delete it, and start again")
	}
	return nil
}

// job changes the branch of a repository.
type job struct {
	repository string
	folder     string
	word       string // what the owner types to agree
	message    string
	in         *bufio.Reader
	out        io.Writer
	upload     func(context.Context) error
}

// do shows what will change, and asks. The list goes last, so servers never see a
// version whose files aren't there.
func (j job) do(ctx context.Context, edit func() error) error {
	if err := j.load(ctx); err != nil {
		return err
	}
	if err := edit(); err != nil {
		return err
	}
	if _, err := output(ctx, j.folder, "git", "add", "--all"); err != nil {
		return err
	}
	diff, err := output(ctx, j.folder, "git", "diff", "--cached")
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(j.out, "%s\nThis goes to every server that looks at %s.\nType %q to publish it: ", diff, j.repository, j.word)
	answer, err := j.in.ReadString('\n')
	if err != nil || strings.TrimSpace(answer) != j.word {
		return errors.New("you didn't agree")
	}
	if err := j.upload(ctx); err != nil {
		return err
	}
	if _, err := output(ctx, j.folder, "git", "commit", "--quiet", "--message", j.message); err != nil {
		return err
	}
	// Never by force: if somebody else has published meanwhile, this fails.
	if _, err := output(ctx, j.folder, "git", "push", "--quiet", "origin", "HEAD:refs/heads/"+branch); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(j.out, "Published. Servers see it within a day, or some minutes after \"Look now\".")
	return nil
}

// load gets the branch, or begins it. It shares no history with main.
func (j job) load(ctx context.Context) error {
	there, err := output(ctx, "", "git", "ls-remote", "--heads", j.repository, "refs/heads/"+branch)
	if err != nil {
		return err
	}
	if len(there) > 0 {
		_, err := output(ctx, "", "git", "clone", "--quiet", "--depth=1", "--branch", branch, j.repository, j.folder)
		return err
	}
	if _, err := output(ctx, "", "git", "init", "--quiet", "--initial-branch", branch, j.folder); err != nil {
		return err
	}
	_, err = output(ctx, j.folder, "git", "remote", "add", "origin", j.repository)
	return err
}

func output(ctx context.Context, folder, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // git and gh
	cmd.Dir, cmd.Stderr = folder, os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", name, args[0], err)
	}
	return out, nil
}
