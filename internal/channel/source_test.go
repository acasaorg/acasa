package channel_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/channel"
)

func website(t *testing.T, handler http.HandlerFunc) channel.Source {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return channel.Source{Site: srv.URL + "/", Key: offline}
}

func TestTheRequestSaysNothing(t *testing.T) {
	var got *http.Request
	site := website(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = w.Write([]byte("text"))
	})
	file, err := site.File(t.Context(), "stable")
	if err != nil || string(file) != "text" {
		t.Fatal(string(file), err)
	}
	if got.URL.String() != "/stable/release.json" || len(got.Header) != 1 || got.Header.Get("User-Agent") != "acasa" {
		t.Errorf("it asks for %s with %v", got.URL, got.Header)
	}
}

func TestAWebsiteThatDoesNotAnswer(t *testing.T) {
	elsewhere := false
	for name, handler := range map[string]http.HandlerFunc{
		"broken": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) },
		"a sign-in page of a Wi-Fi": func(w http.ResponseWriter, r *http.Request) {
			elsewhere = elsewhere || r.URL.Path == "/hello"
			http.Redirect(w, r, "/hello", http.StatusFound)
		},
	} {
		if _, err := website(t, handler).File(t.Context(), "stable"); !errors.Is(err, channel.ErrUnreachable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if elsewhere {
		t.Error("it follows to another page")
	}
	endless := website(t, func(w http.ResponseWriter, _ *http.Request) {
		for {
			if _, err := w.Write(bytes.Repeat([]byte("x"), 1<<16)); err != nil {
				return
			}
		}
	})
	if file, err := endless.File(t.Context(), "stable"); err != nil || len(file) != channel.MaxFile+1 {
		t.Errorf("an endless file: %d bytes, %v", len(file), err)
	}
}

func TestADownloadGoesOnWhereItStopped(t *testing.T) {
	content := []byte(strings.Repeat("0123456789", 20_000))
	r := &channel.Release{Version: "v1.2.0", Archives: map[string]channel.Archive{channel.Processor: {Size: int64(len(content))}}}
	for name, withRanges := range map[string]bool{"a part": true, "always everything": false} {
		var starts []string
		site := website(t, func(w http.ResponseWriter, req *http.Request) {
			if want := "/v1.2.0/" + channel.ArchiveName("v1.2.0", channel.Processor); req.URL.Path != want {
				t.Errorf("it asks for %s", req.URL.Path)
			}
			starts = append(starts, req.Header.Get("Range"))
			from := 0
			if _, err := fmt.Sscanf(req.Header.Get("Range"), "bytes=%d-", &from); err == nil && withRanges {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(content)-1, len(content)))
				w.WriteHeader(http.StatusPartialContent)
			} else {
				from = 0
			}
			end := len(content)
			if len(starts) == 1 {
				end = 100_000 // then the connection breaks
			}
			_, _ = w.Write(content[from:end])
			if end == len(content) {
				_, _ = w.Write([]byte("more than what was signed"))
			}
		})
		got := bytes.Clone(content[:7])
		err := site.Archive(t.Context(), r, 7, time.Minute, func(p []byte) error { got = append(got, p...); return nil })
		if err != nil || !bytes.Equal(got, content) {
			t.Errorf("%s: %d bytes, %v", name, len(got), err)
		}
		if len(starts) != 2 || starts[0] != "bytes=7-" {
			t.Errorf("%s: it began at %q", name, starts)
		}
	}
}

func TestADownloadEnds(t *testing.T) {
	r := &channel.Release{Version: "v1.2.0", Archives: map[string]channel.Archive{channel.Processor: {Size: 100}}}
	short := website(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("x")) })
	full := errors.New("the disk is full")
	if err := short.Archive(t.Context(), r, 0, time.Minute, func([]byte) error { return full }); !errors.Is(err, full) {
		t.Errorf("when nobody takes it: %v", err)
	}
	gone := website(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) })
	if err := gone.Archive(t.Context(), r, 0, 0, func([]byte) error { return nil }); !errors.Is(err, channel.ErrUnreachable) {
		t.Errorf("without patience: %v", err)
	}
	ctx, stop := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, stop)
	if err := gone.Archive(ctx, r, 0, time.Hour, func([]byte) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("stopped: %v", err)
	}
}
