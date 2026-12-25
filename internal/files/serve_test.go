package files

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func ask(t *testing.T, h http.Handler, method, target, body string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestRequests(t *testing.T) {
	tr, dir := tree(t)
	h := Routes(tr)
	write(t, dir+"/a.txt", "hello")
	for _, c := range []struct {
		method, target, body string
		status               int
		answer               string
	}{
		{"POST", "/files/folders", `{"path":"New"}`, 204, ``},
		{"POST", "/files/folders", `{"path":"New"}`, 409, `{"code":"name_taken"}`},
		{"POST", "/files/folders", `{"path":"../New"}`, 422, `{"code":"bad_name"}`},
		{"POST", "/files/folders", `{"paht":"New"}`, 400, `{"code":"bad_request"}`},
		{"POST", "/files/folders", `{"path":"` + strings.Repeat("a", maxRequest) + `"}`, 400, `{"code":"bad_request"}`},
		{"POST", "/files/folders", `{"path":"Two"}{"path":"Three"}`, 400, `{"code":"bad_request"}`},
		{"POST", "/files/move", `{"from":"a.txt","to":"New/b.txt"}`, 204, ``},
		{"POST", "/files/move", `{"from":"a.txt","to":"c.txt"}`, 404, `{"code":"not_found"}`},
		{"POST", "/files/move", `{"from":"New","to":"New/New"}`, 409, `{"code":"into_itself"}`},
		{"GET", "/files/content?path=New", ``, 422, `{"code":"not_a_file"}`},
		{"GET", "/files/list?path=nowhere", ``, 404, `{"code":"not_found"}`},
		// Without a refusal, these would be answered for the top folder.
		{"GET", "/files/list?path=100%", ``, 400, `{"code":"bad_request"}`},
		{"GET", "/files/list?paht=New", ``, 400, `{"code":"bad_request"}`},
		{"GET", "/files/list?path=New;b", ``, 400, `{"code":"bad_request"}`},
		{"GET", "/files/content?path=100%", ``, 400, `{"code":"bad_request"}`},
	} {
		w := ask(t, h, c.method, c.target, c.body)
		if got := strings.TrimSpace(w.Body.String()); w.Code != c.status || got != c.answer {
			t.Errorf("%s %s %.60s: %d %s, want %d %s", c.method, c.target, c.body, w.Code, got, c.status, c.answer)
		}
	}
}

// A damaged date can't be written as text, and must not break the whole folder.
func TestListWithADamagedDate(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/a", "12")
	must(t, os.Chtimes(dir+"/a", time.Time{}, time.Date(12000, 1, 1, 0, 0, 0, 0, time.UTC)))
	w := ask(t, Routes(tr), "GET", "/files/list?path=", "")
	var got listing
	must(t, json.Unmarshal(w.Body.Bytes(), &got))
	if len(got.Entries) != 1 || got.Entries[0].Size != 2 || got.Entries[0].Changed == 0 {
		t.Errorf("got %d %+v", w.Code, got)
	}
}

func TestPartsOfAFile(t *testing.T) {
	tr, dir := tree(t)
	h := Routes(tr)
	write(t, dir+"/film.mp4", "0123456789")
	time.Sleep(2 * settled)
	whole := ask(t, h, "GET", "/files/content?path=film.mp4", "")
	tag := whole.Header().Get("ETag")
	if whole.Code != 200 || whole.Body.String() != "0123456789" || tag == "" {
		t.Fatalf("got %d %q, tag %q", whole.Code, whole.Body, tag)
	}
	part := ask(t, h, "GET", "/files/content?path=film.mp4", "", "Range", "bytes=2-4", "If-Range", tag)
	if part.Code != 206 || part.Body.String() != "234" || part.Header().Get("Content-Range") != "bytes 2-4/10" {
		t.Errorf("got %d %q %v", part.Code, part.Body, part.Header())
	}
	if again := ask(t, h, "GET", "/files/content?path=film.mp4", "", "If-None-Match", tag); again.Code != 304 {
		t.Errorf("not changed: got %d", again.Code)
	}
	// A date can't say that nothing has changed.
	date := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
	part = ask(t, h, "GET", "/files/content?path=film.mp4", "", "Range", "bytes=2-4", "If-Range", date)
	if part.Code != 200 || part.Header().Get("Last-Modified") != "" {
		t.Errorf("compared by date: got %d %v", part.Code, part.Header())
	}

	// The same size and the same date, but another file. Continuing the old download would mix the two.
	info, err := os.Stat(dir + "/film.mp4")
	must(t, err)
	write(t, dir+"/film.mp4", "abcdefghij")
	must(t, os.Chtimes(dir+"/film.mp4", time.Time{}, info.ModTime()))
	time.Sleep(2 * settled) // or it has no version, and nothing would be compared
	part = ask(t, h, "GET", "/files/content?path=film.mp4", "", "Range", "bytes=2-4", "If-Range", tag)
	if part.Code != 200 || part.Body.String() != "abcdefghij" {
		t.Errorf("a changed file: got %d %q", part.Code, part.Body)
	}
}

func TestOnlyHarmlessFilesOpenInTheBrowser(t *testing.T) {
	tr, dir := tree(t)
	h := Routes(tr)
	for name, want := range map[string]string{
		"a.JPG": "inline image/jpeg", "a.pdf": "inline application/pdf", "a.txt": "inline text/plain; charset=utf-8",
		"a.html": "attachment application/octet-stream", "a.svg": "attachment application/octet-stream",
		"a.xml": "attachment application/octet-stream", "a": "attachment application/octet-stream",
		"jpg": "attachment application/octet-stream",
	} {
		write(t, dir+"/"+name, "<script>alert(1)</script>")
		w := ask(t, h, "GET", "/files/content?path="+name, "")
		how, _, _ := strings.Cut(w.Header().Get("Content-Disposition"), ";")
		if got := how + " " + w.Header().Get("Content-Type"); got != want {
			t.Errorf("%s: got %s, want %s", name, got, want)
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: the browser may guess", name)
		}
		if name != "a.pdf" && !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("%s: no sandbox", name)
		}
	}
	if w := ask(t, h, "GET", "/files/content?path=a.pdf&download", ""); !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Error("download was ignored")
	}
	// A name can't add a header or end the quotes.
	name := "Ferien \"ü\"\r\nX-Bad: 1.txt"
	write(t, dir+"/"+name, "x")
	w := ask(t, h, "GET", "/files/content?path="+url.QueryEscape(name), "")
	if got := w.Header().Get("Content-Disposition"); w.Code != 200 || strings.ContainsAny(got, "\r\n") || !strings.Contains(got, "%C3%BC") {
		t.Errorf("got %d %q", w.Code, got)
	}
}

// The clock of the file system moves in steps. A change right after another one
// can have the same time, so a file that has just changed can't be continued.
func TestAFileThatJustChangedHasNoVersion(t *testing.T) {
	tr, dir := tree(t)
	h := Routes(tr)
	write(t, dir+"/a.txt", "0123456789")
	if tag := ask(t, h, "GET", "/files/content?path=a.txt", "").Header().Get("ETag"); tag != "" {
		t.Errorf("got %s", tag)
	}
	time.Sleep(2 * settled)
	if tag := ask(t, h, "GET", "/files/content?path=a.txt", "").Header().Get("ETag"); tag == "" {
		t.Error("it can never be continued")
	}
}
