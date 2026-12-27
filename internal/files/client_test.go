package files

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startTestWorker(t *testing.T, handler http.Handler) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "filed.sock")
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return sock
}

func startRealFileWorker(t *testing.T, dir string) (*Tree, string) {
	t.Helper()
	tree, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = tree.Close() })

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, map[string]string{"status": "ok", "version": "1.2.3"})
	})
	mux.Handle("/", Routes(tree))
	return tree, startTestWorker(t, mux)
}

func TestClientSocketValidationAndPeerUID(t *testing.T) {
	for _, bad := range []string{"", "   ", " /tmp/a.sock", "/tmp/a.sock ", "relative.sock", "@abstract", "\x00abstract", "/tmp/a\x00b"} {
		if _, err := NewClient(bad); err == nil {
			t.Errorf("NewClient(%q) succeeded, want error", bad)
		}
	}

	var nilClient *Client
	nilClient.Close() // must not panic

	dir := t.TempDir()
	_, sock := startRealFileWorker(t, dir)

	myUID := uint32(os.Getuid())
	cOK, err := NewClient(sock, WithExpectedPeerUIDs(myUID))
	if err != nil {
		t.Fatalf("NewClient with own UID: %v", err)
	}
	defer cOK.Close()
	if ver, err := cOK.Health(context.Background()); err != nil || ver != "1.2.3" {
		t.Fatalf("Health with matching UID got %q err=%v", ver, err)
	}

	cBad, err := NewClient(sock, WithExpectedPeerUIDs(myUID+1))
	if err != nil {
		t.Fatalf("NewClient with mismatched UID: %v", err)
	}
	defer cBad.Close()
	if _, err := cBad.Health(context.Background()); !errors.Is(err, ErrWorkerUnavailable) {
		t.Fatalf("Health with mismatched peer UID got %v, want ErrWorkerUnavailable", err)
	}
}

func TestClientHealthListMakeFolderMoveAndRefusalMapping(t *testing.T) {
	dir := t.TempDir()
	_, sock := startRealFileWorker(t, dir)

	c, err := NewClient(sock)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer c.Close()

	ctx := context.Background()
	ver, err := c.Health(ctx)
	if err != nil || ver != "1.2.3" {
		t.Fatalf("Health got %q err=%v", ver, err)
	}

	// Special characters in folder and file names round-trip cleanly!
	special := "docs 100% ?#&+;="
	if err := c.MakeFolder(ctx, special); err != nil {
		t.Fatalf("MakeFolder special: %v", err)
	}
	if err := c.MakeFolder(ctx, special); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("duplicate MakeFolder got %v, want ErrNameTaken", err)
	}

	entries, more, err := c.List(ctx, "")
	if err != nil || more || len(entries) != 1 || entries[0].Name != special || entries[0].Kind != Folder {
		t.Fatalf("List root got entries=%+v more=%v err=%v", entries, more, err)
	}

	if err := c.Move(ctx, special, "archive"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if err := c.Move(ctx, "archive", "archive/sub"); !errors.Is(err, ErrIntoItself) {
		t.Fatalf("Move into itself got %v, want ErrIntoItself", err)
	}
	if _, _, err := c.List(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("List missing got %v, want ErrNotFound", err)
	}
	if err := c.MakeFolder(ctx, ".acasa-uploads"); !errors.Is(err, ErrBadName) {
		t.Fatalf("MakeFolder .acasa-* got %v, want ErrBadName", err)
	}

	// Dead socket maps to ErrWorkerUnavailable (distinct from refusal *Error).
	dead, err := NewClient(filepath.Join(t.TempDir(), "missing.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer dead.Close()
	_, err = dead.Health(ctx)
	if !errors.Is(err, ErrWorkerUnavailable) {
		t.Fatalf("dead socket got %v, want ErrWorkerUnavailable", err)
	}
	var refusal *Error
	if errors.As(err, &refusal) {
		t.Fatalf("ErrWorkerUnavailable must not match refusal *Error")
	}
}

func TestClientStreamContentFullHTTPMatrixAndHeaderIsolation(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("clip.txt", "0123456789")
	mustWrite("evil.html", "<script>alert(1)</script>")
	mustWrite("doc.pdf", "%PDF-1.7\nhello")
	time.Sleep(150 * time.Millisecond) // allow ETag settled window

	_, sock := startRealFileWorker(t, dir)
	c, err := NewClient(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := context.Background()

	// 1. 206 Partial Content + sensitive request headers stripped.
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/files/content", nil)
	req.Header.Set("Range", "bytes=2-5")
	req.Header.Set("Cookie", "acasa_session=secret")
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	rec := httptest.NewRecorder()
	started, err := c.StreamContent(ctx, rec, req, "clip.txt", false)
	if err != nil || !started || rec.Code != http.StatusPartialContent || rec.Body.String() != "2345" {
		t.Fatalf("206 range got started=%v code=%d body=%q err=%v", started, rec.Code, rec.Body.String(), err)
	}
	etagVal := rec.Header().Get("ETag")
	if etagVal == "" {
		t.Fatalf("expected settled ETag header")
	}

	// 2. 304 Not Modified via If-None-Match.
	req304 := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	req304.Header.Set("If-None-Match", etagVal)
	rec304 := httptest.NewRecorder()
	started, err = c.StreamContent(ctx, rec304, req304, "clip.txt", false)
	if err != nil || !started || rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("304 got started=%v code=%d body=%q err=%v", started, rec304.Code, rec304.Body.String(), err)
	}

	// 3. 412 Precondition Failed via mismatched If-Match.
	req412 := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	req412.Header.Set("If-Match", `"definitely-wrong-etag"`)
	rec412 := httptest.NewRecorder()
	started, err = c.StreamContent(ctx, rec412, req412, "clip.txt", false)
	if err != nil || !started || rec412.Code != http.StatusPreconditionFailed || rec412.Body.Len() != 0 {
		t.Fatalf("412 got started=%v code=%d body=%q err=%v", started, rec412.Code, rec412.Body.String(), err)
	}

	// 4. 416 Range Not Satisfiable (no Content-Disposition, Content-Range preserved).
	req416 := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	req416.Header.Set("Range", "bytes=999-1000")
	rec416 := httptest.NewRecorder()
	started, err = c.StreamContent(ctx, rec416, req416, "clip.txt", false)
	if err != nil || !started || rec416.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("416 got started=%v code=%d err=%v", started, rec416.Code, err)
	}
	if rec416.Header().Get("Content-Range") != "bytes */10" || rec416.Header().Get("Content-Disposition") != "" {
		t.Fatalf("416 headers wrong: CR=%q CD=%q", rec416.Header().Get("Content-Range"), rec416.Header().Get("Content-Disposition"))
	}

	// 5. HEAD preserves Content-Length and sends empty body.
	reqHead := httptest.NewRequestWithContext(ctx, http.MethodHead, "/", nil)
	recHead := httptest.NewRecorder()
	started, err = c.StreamContent(ctx, recHead, reqHead, "clip.txt", false)
	if err != nil || !started || recHead.Code != http.StatusOK || recHead.Header().Get("Content-Length") != "10" || recHead.Body.Len() != 0 {
		t.Fatalf("HEAD got started=%v code=%d cl=%q body=%d err=%v", started, recHead.Code, recHead.Header().Get("Content-Length"), recHead.Body.Len(), err)
	}

	// 6. HTML forced to attachment + octet-stream + sandbox CSP.
	recHTML := httptest.NewRecorder()
	started, err = c.StreamContent(ctx, recHTML, nil, "evil.html", false)
	if err != nil || !started || recHTML.Code != http.StatusOK {
		t.Fatalf("evil.html got started=%v code=%d err=%v", started, recHTML.Code, err)
	}
	if !strings.HasPrefix(recHTML.Header().Get("Content-Disposition"), "attachment") ||
		recHTML.Header().Get("Content-Type") != "application/octet-stream" ||
		recHTML.Header().Get("X-Content-Type-Options") != "nosniff" ||
		recHTML.Header().Get("Content-Security-Policy") != sandboxCSP {
		t.Fatalf("evil.html headers unsafe: %v", recHTML.Header())
	}

	// 7. Inline PDF overrides Protect's object-src 'none', while download=true forces attachment + sandbox!
	recPDF := httptest.NewRecorder()
	recPDF.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'") // simulate Protect
	started, err = c.StreamContent(ctx, recPDF, nil, "doc.pdf", false)
	if err != nil || !started || recPDF.Header().Get("Content-Security-Policy") != pdfInlineCSP {
		t.Fatalf("inline PDF CSP got %q (started=%v err=%v)", recPDF.Header().Get("Content-Security-Policy"), started, err)
	}
	recPDFdl := httptest.NewRecorder()
	started, err = c.StreamContent(ctx, recPDFdl, nil, "doc.pdf", true)
	if err != nil || !started || !strings.HasPrefix(recPDFdl.Header().Get("Content-Disposition"), "attachment") ||
		recPDFdl.Header().Get("Content-Security-Policy") != sandboxCSP {
		t.Fatalf("download PDF headers wrong: %v", recPDFdl.Header())
	}

	// 8. Non-GET/HEAD method rejected before dialing.
	recPost := httptest.NewRecorder()
	started, err = c.StreamContent(ctx, recPost, httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil), "clip.txt", false)
	if err == nil || started {
		t.Fatalf("POST StreamContent got started=%v err=%v, want error", started, err)
	}

	// 9. Missing file returns ErrNotFound without writing headers (started=false).
	rec404 := httptest.NewRecorder()
	started, err = c.StreamContent(ctx, rec404, nil, "nope.txt", false)
	if !errors.Is(err, ErrNotFound) || started {
		t.Fatalf("missing file got started=%v err=%v, want started=false ErrNotFound", started, err)
	}
}

func TestClientHostileWorkerDefenseInDepth(t *testing.T) {
	ctx := context.Background()

	// Hostile worker trying to inject XSS HTML/headers, redirects, Set-Cookie,
	// JSON amplification (>maxEntries), all 13 error codes, and mid-stream EOF!
	var sawHeaders http.Header
	sock := startTestWorker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawHeaders = r.Header.Clone()
		switch r.URL.Path {
		case "/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"degraded","version":"1.0.0"}`)
		case "/files/list":
			switch r.URL.Query().Get("path") {
			case "amplify":
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"entries":[`)
				for i := range maxEntries + 5 {
					if i > 0 {
						_, _ = io.WriteString(w, ",")
					}
					_, _ = io.WriteString(w, `{}`)
				}
				_, _ = io.WriteString(w, `],"more":false}`)
			case "503":
				w.WriteHeader(http.StatusServiceUnavailable)
			case "bad_request":
				answer(w, http.StatusBadRequest, map[string]string{"code": "bad_request"})
			default:
				code := r.URL.Query().Get("path")
				answer(w, http.StatusConflict, map[string]string{"code": code})
			}
		case "/files/content":
			switch r.URL.Query().Get("path") {
			case "redirect":
				w.Header().Set("Location", "http://169.254.169.254/latest/meta-data/")
				w.WriteHeader(http.StatusFound)
			case "xss":
				// Compromised worker tries to serve inline HTML with permissive CSP & Set-Cookie!
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Content-Disposition", `inline; filename="pwn.html"`)
				w.Header().Set("Content-Security-Policy", "default-src * 'unsafe-inline'")
				w.Header().Set("X-Content-Type-Options", "none")
				w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
				w.Header().Set("Set-Cookie", "evil=1")
				w.Header().Set("Access-Control-Allow-Origin", "*")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "<script>steal()</script>")
			case "midstream-crash":
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.Header().Set("Content-Length", "1000")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "partial")
				if hj, ok := w.(http.Hijacker); ok {
					conn, _, err := hj.Hijack()
					if err == nil {
						_ = conn.Close()
					}
				}
			}
		}
	}))

	c, err := NewClient(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// 1. Degraded health -> ErrWorkerUnavailable.
	if _, err := c.Health(ctx); !errors.Is(err, ErrWorkerUnavailable) {
		t.Fatalf("degraded health got %v, want ErrWorkerUnavailable", err)
	}

	// 2. Hostile worker XSS attempt MUST be neutralized by Client!
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	req.Header.Set("Cookie", "session=topsecret")
	req.Header.Set("Authorization", "Bearer topsecret")
	rec := httptest.NewRecorder()
	started, err := c.StreamContent(ctx, rec, req, "xss", false)
	if err != nil || !started {
		t.Fatalf("xss stream got started=%v err=%v", started, err)
	}
	if sawHeaders.Get("Cookie") != "" || sawHeaders.Get("Authorization") != "" {
		t.Fatalf("sensitive request headers leaked to worker: %v", sawHeaders)
	}
	if rec.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		rec.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" ||
		rec.Header().Get("Content-Security-Policy") != sandboxCSP ||
		rec.Header().Get("Set-Cookie") != "" ||
		rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("hostile worker headers were not neutralized: %v", rec.Header())
	}

	// 3. Redirect is never followed and Location is never copied.
	recRedir := httptest.NewRecorder()
	started, err = c.StreamContent(ctx, recRedir, nil, "redirect", false)
	if err == nil || started || recRedir.Header().Get("Location") != "" {
		t.Fatalf("redirect should fail without writing headers: started=%v err=%v loc=%q", started, err, recRedir.Header().Get("Location"))
	}

	// 4. Mid-stream worker crash reports started=true AND ErrWorkerUnavailable!
	recCrash := httptest.NewRecorder()
	started, err = c.StreamContent(ctx, recCrash, nil, "midstream-crash", false)
	if !started || !errors.Is(err, ErrWorkerUnavailable) {
		t.Fatalf("midstream crash got started=%v err=%v, want started=true ErrWorkerUnavailable", started, err)
	}

	// 5. JSON amplification (>maxEntries) rejected cleanly!
	if _, _, err := c.List(ctx, "amplify"); err == nil || !strings.Contains(err.Error(), "exceeds maximum") {
		t.Fatalf("JSON amplification got %v, want max entries error", err)
	}

	// 6. All 13 refusal codes map faithfully to their exact *Error sentinels.
	for code, want := range knownErrorCodes {
		if _, _, err := c.List(ctx, code); !errors.Is(err, want) {
			t.Errorf("code %q got %v, want %v", code, err, want)
		}
	}

	// 7. Protocol bad_request is NOT masked as ErrBadName.
	if _, _, err := c.List(ctx, "bad_request"); err == nil || errors.Is(err, ErrBadName) {
		t.Fatalf("bad_request got %v, want non-ErrBadName protocol error", err)
	}

	// 8. Worker 503 with active ctx -> ErrWorkerUnavailable, while cancelled ctx -> context.Canceled!
	if _, _, err := c.List(ctx, "503"); !errors.Is(err, ErrWorkerUnavailable) {
		t.Fatalf("503 got %v, want ErrWorkerUnavailable", err)
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := c.List(canceledCtx, "503"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx got %v, want context.Canceled", err)
	}
}

func TestDecodeListingBoundedDamagedTimestamp(t *testing.T) {
	raw, _ := json.Marshal(listing{
		Entries: []entry{{Name: "a", Kind: File, Link: true, Damaged: true, Size: 42, Changed: 0}},
		More:    true,
	})
	entries, more, err := decodeListingBounded(strings.NewReader(string(raw)))
	if err != nil || !more || len(entries) != 1 || !entries[0].Damaged || !entries[0].Link || !entries[0].Changed.IsZero() {
		t.Fatalf("decodeListingBounded got entries=%+v more=%v err=%v", entries, more, err)
	}
	if _, _, err := decodeListingBounded(strings.NewReader(`{"entries":[]}`)); err != nil {
		t.Fatalf("empty listing failed: %v", err)
	}
}

// A refusal that the client doesn't know becomes an internal error for the person.
func TestTheClientKnowsEveryRefusal(t *testing.T) {
	for e := range statuses {
		if knownErrorCodes[e.Code] != e {
			t.Errorf("the client doesn't know %q", e.Code)
		}
	}
}
