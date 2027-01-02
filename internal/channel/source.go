package channel

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"time"
)

// site is the website with the releases, such as https://example.com/releases.
// There is none yet, see offlineKey.
var site string

// ErrUnreachable means that the website didn't send what it should. Perhaps
// there is no internet.
var ErrUnreachable = errors.New("the website with the releases can't be reached")

// Source is where the releases of acasa come from.
type Source struct {
	Site string
	Key  ed25519.PublicKey // nobody else may sign
}

// Built is the source that this version was built with.
func Built() Source { return Source{Site: site, Key: OfflineKey()} }

// Known says whether there is a source at all.
func (s Source) Known() bool { return s.Site != "" && s.Key != nil }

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

// client follows no redirects. They would tell another website that this server
// uses acasa, and a Wi-Fi that wants a sign-in first answers with one.
var client = &http.Client{
	Transport: func() http.RoundTripper {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.DisableCompression = true
		return t
	}(),
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// get asks like for any other file. The request says nothing about this server,
// not even its version.
func (s Source) get(ctx context.Context, name string, from int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(s.Site, "/")+"/"+name, nil)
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
		return nil, fmt.Errorf("%w: %s", ErrUnreachable, res.Status)
	}
	return res, nil
}

// File loads the release.json of a channel. Open checks it.
func (s Source) File(ctx context.Context, channel string) ([]byte, error) {
	return s.Small(ctx, channel+"/release.json", MaxFile)
}

// Small loads a small file of the website. One that is too large comes back one
// byte longer than most, and whoever checks the file refuses it.
func (s Source) Small(ctx context.Context, name string, most int64) ([]byte, error) {
	ctx, stop := context.WithTimeout(ctx, listTime)
	defer stop()
	res, err := s.get(ctx, name, 0)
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
// signed size and never more. When the connection breaks, it goes on where it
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
	res, err := s.get(ctx, version+"/"+ArchiveName(version, Processor), from)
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
