package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestSearchBasicCaseInsensitiveUnicodeAndSkipsAcasaAndSymlinks(t *testing.T) {
	tr, dir := tree(t)
	outside := t.TempDir()
	write(t, outside+"/report-outside.txt", "secret")

	write(t, dir+"/docs/Report-2026.pdf", "pdfdata")
	write(t, dir+"/docs/nested/quarterly_REPORT.txt", "txt")
	write(t, dir+"/docs/Übung.txt", "de")
	write(t, dir+"/docs/Cafe\u0301.pdf", "nfd") // NFD filename matched by NFC query "café"
	write(t, dir+"/photos/vacation.jpg", "jpg")
	write(t, dir+"/.acasa-uploads/1000/report-hidden.txt", "hidden")
	write(t, dir+"/docs/.acasa-trash/1000/report-trashed.txt", "trashed")
	must(t, os.Mkdir(dir+"/docs/ReportFolder", 0o755))
	must(t, unix.Mkfifo(dir+"/docs/report-pipe", 0o644))
	must(t, os.Symlink(outside, dir+"/docs/link-outside"))
	must(t, os.Symlink(dir+"/docs", dir+"/docs/loop"))
	must(t, os.Symlink(outside+"/report-outside.txt", dir+"/docs/report-link.txt"))
	must(t, os.Symlink("docs/nested", dir+"/alias"))
	must(t, os.Symlink(".acasa-uploads/1000", dir+"/acasa-link"))

	results, more, err := tr.Search(t.Context(), "", "report", 0)
	must(t, err)
	if more {
		t.Fatal("more=true for tiny tree")
	}
	var got []string
	for _, r := range results {
		got = append(got, fmt.Sprintf("%s:%s:link=%t:%d", r.Path, r.Kind, r.Link, r.Size))
	}
	want := []string{
		"docs/Report-2026.pdf:file:link=false:7",
		"docs/ReportFolder:folder:link=false:0",
		"docs/nested/quarterly_REPORT.txt:file:link=false:3",
		"docs/report-link.txt:other:link=true:0",
		"docs/report-pipe:other:link=false:0",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", got, want)
	}

	// Unicode case folding + NFC/NFD normalization.
	uRes, _, err := tr.Search(t.Context(), "", "übung", 0)
	must(t, err)
	if len(uRes) != 1 || uRes[0].Path != "docs/Übung.txt" {
		t.Fatalf("unicode search got %+v", uRes)
	}
	cRes, _, err := tr.Search(t.Context(), "", "Caf\u00e9", 0)
	must(t, err)
	if len(cRes) != 1 || cRes[0].Path != "docs/Cafe\u0301.pdf" {
		t.Fatalf("NFC/NFD search got %+v", cRes)
	}

	// Internal symlink folder parameter resolves to canonical path.
	aliasRes, _, err := tr.Search(t.Context(), "alias", "report", 0)
	must(t, err)
	if len(aliasRes) != 1 || aliasRes[0].Path != "docs/nested/quarterly_REPORT.txt" {
		t.Fatalf("alias search got %+v", aliasRes)
	}

	// Symlinks to outside, loops, .acasa-*, files, and FIFOs as folder parameter are refused.
	_, _, err = tr.Search(t.Context(), "docs/link-outside", "report", 0)
	wants(t, "outside folder", err, ErrOutside)
	_, _, err = tr.Search(t.Context(), "acasa-link", "report", 0)
	wants(t, "acasa symlink folder", err, ErrBadName)
	_, _, err = tr.Search(t.Context(), "docs/report-pipe", "report", 0)
	wants(t, "fifo folder", err, ErrNotAFolder)
	_, _, err = tr.Search(t.Context(), "docs/Report-2026.pdf", "report", 0)
	wants(t, "file folder", err, ErrNotAFolder)
	_, _, err = tr.Search(t.Context(), "no-such-dir", "report", 0)
	wants(t, "missing folder", err, ErrNotFound)
}

func TestSearchDepthLimitPreservesSiblingsAndDamagedAncestorPath(t *testing.T) {
	tr, dir := tree(t)

	// Deep branch exceeding maxSearchDepth alongside a sibling match:
	// hitting maxSearchDepth MUST NOT suppress sibling matches!
	origDepth := maxSearchDepth
	maxSearchDepth = 3
	t.Cleanup(func() { maxSearchDepth = origDepth })

	write(t, filepath.Join(dir, "0-deep", "b", "c", "d", "deep-target.txt"), "deep")
	write(t, filepath.Join(dir, "z-sibling", "target.txt"), "found")

	res, more, err := tr.Search(t.Context(), "", "target", 0)
	must(t, err)
	if !more {
		t.Fatal("expected more=true when deep branch truncated")
	}
	if len(res) != 1 || res[0].Path != "z-sibling/target.txt" {
		t.Fatalf("sibling match suppressed by deep branch: got %+v", res)
	}
	maxSearchDepth = origDepth

	// Invalid UTF-8 in ancestor directory MUST mark Damaged=true on fullPath!
	badDir := filepath.Join(dir, "bad\xffdir")
	must(t, os.Mkdir(badDir, 0o755))
	write(t, filepath.Join(badDir, "clean.txt"), "x")
	write(t, filepath.Join(dir, "bad\xffleaf.txt"), "y")

	dmgRes, _, err := tr.Search(t.Context(), "", "clean.txt", 0)
	must(t, err)
	if len(dmgRes) != 1 || !dmgRes[0].Damaged {
		t.Fatalf("expected Damaged=true for invalid UTF-8 ancestor, got %+v", dmgRes)
	}
	leafRes, _, err := tr.Search(t.Context(), "", "leaf.txt", 0)
	must(t, err)
	if len(leafRes) != 1 || !leafRes[0].Damaged {
		t.Fatalf("expected Damaged=true for invalid UTF-8 leaf, got %+v", leafRes)
	}
}

func TestSearchLimitsTimeoutSemaphoreAndCancel(t *testing.T) {
	tr, dir := tree(t)
	for i := range 10 {
		write(t, fmt.Sprintf("%s/item-%02d.txt", dir, i), "x")
	}

	// Exact limit boundary: 10 matches with limit=10 -> more=false; limit=5 -> more=true.
	res10, more10, err := tr.Search(t.Context(), "", "item-", 10)
	must(t, err)
	if len(res10) != 10 || more10 {
		t.Fatalf("exact limit=10 got len=%d more=%t", len(res10), more10)
	}
	res5, more5, err := tr.Search(t.Context(), "", "item-", 5)
	must(t, err)
	if len(res5) != 5 || !more5 {
		t.Fatalf("limit=5 got len=%d more=%t", len(res5), more5)
	}

	// Visited entry cap: exact boundary vs exceeded.
	origVisited := maxSearchVisited
	maxSearchVisited = 10
	t.Cleanup(func() { maxSearchVisited = origVisited })
	_, moreExact, err := tr.Search(t.Context(), "", "nomatch", 0)
	must(t, err)
	if moreExact {
		t.Fatal("exact visited==10 should not set more=true")
	}
	maxSearchVisited = 6
	_, moreOver, err := tr.Search(t.Context(), "", "nomatch", 0)
	must(t, err)
	if !moreOver {
		t.Fatal("expected more=true when maxSearchVisited exceeded")
	}
	maxSearchVisited = origVisited

	// Timeout returns more=true quickly without error.
	origTimeout := searchTimeout
	searchTimeout = -time.Second
	t.Cleanup(func() { searchTimeout = origTimeout })
	_, moreTimeout, err := tr.Search(t.Context(), "", "item", 0)
	must(t, err)
	if !moreTimeout {
		t.Fatal("expected more=true on expired searchTimeout")
	}
	searchTimeout = origTimeout

	// Separate search semaphore: saturating searches MUST NOT block List!
	for range maxSearches {
		tr.searches <- struct{}{}
	}
	t.Cleanup(func() {
		for len(tr.searches) > 0 {
			<-tr.searches
		}
	})
	entries, _, err := tr.List(t.Context(), "")
	must(t, err)
	if len(entries) != 10 {
		t.Fatalf("List blocked or failed while searches full: got %d", len(entries))
	}
	// A new Search respects ctx cancellation while waiting for semaphore.
	ctxShort, cancelShort := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancelShort()
	if _, _, err := tr.Search(ctxShort, "", "item", 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked Search got %v, want DeadlineExceeded", err)
	}
}

func TestSearchSkipsUnreadableSubdirAndValidatesInput(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/ok/match.txt", "hi")
	write(t, dir+"/secret/match.txt", "no")
	must(t, os.Chmod(dir+"/secret", 0o000))
	t.Cleanup(func() { _ = os.Chmod(dir+"/secret", 0o700) })

	if os.Geteuid() != 0 {
		res, _, err := tr.Search(t.Context(), "", "match", 0)
		must(t, err)
		if len(res) != 1 || res[0].Path != "ok/match.txt" {
			t.Fatalf("expected only readable match, got %+v", res)
		}
		_, _, err = tr.Search(t.Context(), "secret", "match", 0)
		wants(t, "unreadable start folder", err, ErrNotAllowed)
	}

	// Control characters at query edges AND inside query must all be rejected.
	for _, badQ := range []string{
		"", "   ", "a\x00b", "a\nb", "\nreport", "report\r\n", "\treport",
		"bad\ufffd", strings.Repeat("a", maxSearchQueryBytes+1),
	} {
		_, _, err := tr.Search(t.Context(), "", badQ, 0)
		wants(t, "bad query", err, ErrBadName)
	}
	for _, badPath := range []string{"../etc", ".acasa-uploads", "ok/.acasa-trash"} {
		_, _, err := tr.Search(t.Context(), badPath, "match", 0)
		wants(t, "bad path "+badPath, err, ErrBadName)
	}
}

func TestSearchHTTPRoute(t *testing.T) {
	tr, dir := tree(t)
	h := Routes(tr)
	write(t, dir+"/notes/hello.txt", "hello")
	must(t, os.Chtimes(dir+"/notes/hello.txt", time.Time{}, time.Date(12000, 1, 1, 0, 0, 0, 0, time.UTC)))

	w := ask(t, h, "GET", "/files/search?path=&q=HELLO&limit=10", "")
	if w.Code != 200 {
		t.Fatalf("GET /files/search: %d %s", w.Code, w.Body.String())
	}
	var got searchListing
	must(t, json.Unmarshal(w.Body.Bytes(), &got))
	if len(got.Results) != 1 || got.Results[0].Path != "notes/hello.txt" || got.Results[0].Size != 5 || got.Results[0].Changed == 0 || got.More {
		t.Fatalf("unexpected search HTTP result: %+v", got)
	}

	for _, badURL := range []string{
		"/files/search?path=",
		"/files/search?q=hello",
		"/files/search?path=&q=hello&limit=",
		"/files/search?path=&q=hello&limit=0",
		"/files/search?path=&q=hello&limit=-1",
		"/files/search?path=&q=hello&limit=abc",
		"/files/search?path=100%&q=hello",
	} {
		wBad := ask(t, h, "GET", badURL, "")
		if wBad.Code != 400 {
			t.Errorf("%s: got %d %s, want 400", badURL, wBad.Code, wBad.Body.String())
		}
	}
	if wEmptyQ := ask(t, h, "GET", "/files/search?path=&q=", ""); wEmptyQ.Code != 422 {
		t.Errorf("empty q got %d, want 422", wEmptyQ.Code)
	}
}
