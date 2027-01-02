package channel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"time"
)

// site is for builds for tests, which look there instead of on GitHub. With "none",
// they look nowhere.
var site string

// Only what is in our organisation on GitHub is trusted, so nobody can change these
// addresses in the settings. docs/architecture/releases.md has the reasons.
const (
	branch = "/refs/heads/releases"
	files  = "https://raw.githubusercontent.com/acasaorg/"
)

var github = Source{
	Versions: files + "acasa" + branch,
	Apps:     files + "acasa-apps" + branch,
	Archives: "https://github.com/acasaorg/acasa/releases/download",
}

// ErrUnreachable means that the website didn't send what it should. Perhaps
// there is no internet.
var ErrUnreachable = errors.New("GitHub can't be reached")

// ErrTooOften is an ErrUnreachable, too. GitHub wants to be asked less often.
var ErrTooOften = fmt.Errorf("%w: it was asked too often", ErrUnreachable)

// Source has the addresses where everything comes from.
type Source struct {
	Versions string // <channel>/release.json
	Apps     string // index.json, and <app>/<version>/
	Archives string // <version>/<archive>
}

// At is one website for everything, for tests.
func At(site string) Source {
	site = strings.TrimSuffix(site, "/")
	return Source{Versions: site, Apps: site + "/apps", Archives: site}
}

// Built is the source for a version of acasa. One that somebody built themselves
// belongs to no channel, so there is none.
func Built(version string) Source {
	switch {
	case Of(version) == "" || site == "none":
		return Source{}
	case site != "":
		return At(site)
	}
	return github
}

// Known says whether there is a source at all.
func (s Source) Known() bool { return s.Versions != "" }

// Processor is the one of this server.
const Processor = runtime.GOARCH

const (
	listTime = 30 * time.Second
	// silence is how long a download may stand still before it begins again
	// with a new connection.
	silence   = 30 * time.Second
	firstRest = time.Second
	longRest  = 30 * time.Second
)

var transport = func() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableCompression = true
	return t
}()

// forLists follows no redirects, because a Wi-Fi that wants a sign-in first answers
// with one.
var forLists = &http.Client{
	Transport:     transport,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// forArchives follows GitHub to where it keeps the files of a release. That address
// ends after some time, so each part of a download begins at the lasting one.
var forArchives = &http.Client{Transport: transport, CheckRedirect: onlyHTTPS}

func onlyHTTPS(next *http.Request, before []*http.Request) error {
	if next.URL.Scheme != "https" || len(before) > 3 {
		return http.ErrUseLastResponse
	}
	next.Header.Del("Referer")
	return nil
}

// get asks like for any other file. The request says nothing about this server,
// not even its version.
func get(ctx context.Context, client *http.Client, address string, from int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "acasa")
	if from > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", from))
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	if res.StatusCode != http.StatusOK && (from == 0 || res.StatusCode != http.StatusPartialContent) {
		_ = res.Body.Close()
		if res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("%w (%s)", ErrTooOften, res.Status)
		}
		return nil, fmt.Errorf("%w: %s", ErrUnreachable, res.Status)
	}
	return res, nil
}

// File loads the release.json of a channel. Open checks it.
func (s Source) File(ctx context.Context, channel string) ([]byte, error) {
	return small(ctx, s.Versions+"/"+channel+"/release.json", MaxFile)
}

// AppFile loads a small file about the apps. One that is too large comes back one byte
// longer than most, and whoever checks the file refuses it.
func (s Source) AppFile(ctx context.Context, name string, most int64) ([]byte, error) {
	return small(ctx, s.Apps+"/"+name, most)
}

func small(ctx context.Context, address string, most int64) ([]byte, error) {
	ctx, stop := context.WithTimeout(ctx, listTime)
	defer stop()
	res, err := get(ctx, forLists, address, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	file, err := io.ReadAll(io.LimitReader(res.Body, most+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	return file, nil
}

// refused is an error of whoever takes the bytes.
type refused struct{ error }

func (r refused) Unwrap() error { return r.error }

// Archive passes on the bytes of an archive after the first ones, up to the
// size in the list and never more. When the connection breaks, it goes on where it
// was, until nothing has arrived for as long as patience. Nobody has compared
// the checksum yet.
func (s Source) Archive(ctx context.Context, version string, from, size int64, patience time.Duration, take func([]byte) error) error {
	last, rest := time.Now(), firstRest
	for from < size {
		n, err := s.piece(ctx, version, from, size, take)
		from += n
		var no refused
		switch {
		case errors.As(err, &no):
			return no.error
		case ctx.Err() != nil:
			return ctx.Err()
		case from >= size:
			return nil
		case n > 0:
			last, rest = time.Now(), firstRest
		case time.Since(last) >= patience:
			return err
		case errors.Is(err, ErrTooOften):
			rest = longRest
		}
		select {
		case <-time.After(rest):
		case <-ctx.Done():
			return ctx.Err()
		}
		rest = min(2*rest, longRest)
	}
	return nil
}

func (s Source) piece(ctx context.Context, version string, from, size int64, take func([]byte) error) (n int64, err error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	still := time.AfterFunc(silence, stop)
	defer still.Stop()
	res, err := get(ctx, forArchives, s.Archives+"/"+version+"/"+ArchiveName(version, Processor), from)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()
	body := io.Reader(&alive{res.Body, still})
	if from > 0 {
		if res.StatusCode == http.StatusOK { // it can only begin at the beginning
			if _, err := io.CopyN(io.Discard, body, from); err != nil {
				return 0, fmt.Errorf("%w: %w", ErrUnreachable, err)
			}
		} else if !strings.HasPrefix(res.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", from)) {
			return 0, fmt.Errorf("%w: it sends another part of the file", ErrUnreachable)
		}
	}
	buffer := make([]byte, 32<<10)
	for body = io.LimitReader(body, size-from); ; {
		m, err := body.Read(buffer)
		if m > 0 {
			if err := take(buffer[:m]); err != nil {
				return n, refused{err}
			}
			n += int64(m)
		}
		if errors.Is(err, io.EOF) {
			return n, fmt.Errorf("%w: the file ends too early", ErrUnreachable)
		}
		if err != nil {
			return n, fmt.Errorf("%w: %w", ErrUnreachable, err)
		}
	}
}

// alive resets a timer with everything that arrives.
type alive struct {
	io.Reader
	timer *time.Timer
}

func (a *alive) Read(p []byte) (int, error) {
	n, err := a.Reader.Read(p)
	if n > 0 {
		a.timer.Reset(silence)
	}
	return n, err
}
