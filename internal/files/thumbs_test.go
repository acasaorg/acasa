package files

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestThumbnailsRouteAndSecurity(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(t.TempDir(), "thumbs")

	photo := makeTestPNG(t, 640, 480)
	if err := os.WriteFile(filepath.Join(dir, "holiday.png"), photo, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "xss.svg"), []byte(`<svg onload="alert(1)"/>`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, ".acasa-secret"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".acasa-secret", "hidden.png"), photo, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("holiday.png", filepath.Join(dir, "link.png")); err != nil {
		t.Fatal(err)
	}

	tree, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tree.Close() }()

	// Before EnableThumbnails, requests return not_possible (422).
	h := Routes(tree)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/files/thumb?path=holiday.png", nil))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "not_possible") {
		t.Fatalf("disabled thumbs: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Open("") must fail instead of opening CWD.
	if _, err := Open(""); err == nil {
		t.Fatal("Open(\"\") succeeded; want error")
	}

	// Cache directory inside source folder (including ..name prefix and symlinked parent) must be refused.
	if err := tree.EnableThumbnails(filepath.Join(dir, "inside-cache")); !errors.Is(err, ErrNotPossible) {
		t.Fatalf("cache inside source dir: err=%v, want ErrNotPossible", err)
	}
	if err := tree.EnableThumbnails(filepath.Join(dir, "..thumbs")); !errors.Is(err, ErrNotPossible) {
		t.Fatalf("..thumbs cache inside source dir: err=%v, want ErrNotPossible", err)
	}
	symParent := filepath.Join(t.TempDir(), "sym-to-source")
	if err := os.Symlink(filepath.Join(dir, "sub"), symParent); err != nil {
		t.Fatal(err)
	}
	if err := tree.EnableThumbnails(filepath.Join(symParent, "cache")); !errors.Is(err, ErrNotPossible) {
		t.Fatalf("symlink parent resolving inside source dir: err=%v, want ErrNotPossible", err)
	}

	if err := tree.EnableThumbnails(cacheDir); err != nil {
		t.Fatalf("EnableThumbnails: %v", err)
	}
	// Enabling twice must fail cleanly without leaking the second generator.
	if err := tree.EnableThumbnails(filepath.Join(t.TempDir(), "second")); err == nil {
		t.Fatal("second EnableThumbnails succeeded; want error")
	}

	// Valid image thumbnail with quantized width.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/files/thumb?path=holiday.png&w=256", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET thumb: status=%d body=%q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Errorf("Content-Type = %q, want image/jpeg", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", got)
	}
	if got := rec.Header().Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
		t.Errorf("CORP = %q", got)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != sandboxCSP {
		t.Errorf("CSP = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-cache" {
		t.Errorf("Cache-Control = %q", got)
	}
	etag := rec.Header().Get("ETag")
	if !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) || len(etag) < 10 {
		t.Fatalf("unexpected ETag %q", etag)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode thumb jpeg: %v", err)
	}
	if b := decoded.Bounds(); b.Dx() != 256 || b.Dy() != 192 {
		t.Errorf("thumb size = %dx%d, want 256x192", b.Dx(), b.Dy())
	}

	// HEAD returns headers and Content-Length with empty body.
	headRec := httptest.NewRecorder()
	h.ServeHTTP(headRec, httptest.NewRequestWithContext(t.Context(), http.MethodHead, "/files/thumb?path=holiday.png&w=256", nil))
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Errorf("HEAD thumb: status=%d len=%d", headRec.Code, headRec.Body.Len())
	}
	if headRec.Header().Get("Content-Length") != strconv.Itoa(rec.Body.Len()) {
		t.Errorf("HEAD Content-Length=%q, want %d", headRec.Header().Get("Content-Length"), rec.Body.Len())
	}

	// If-None-Match exact, weak, and wildcard return 304 Not Modified with empty body.
	for _, inm := range []string{etag, "W/" + etag, `"other", ` + etag, "*"} {
		nm := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/files/thumb?path=holiday.png&w=256", nil)
		req.Header.Set("If-None-Match", inm)
		h.ServeHTTP(nm, req)
		if nm.Code != http.StatusNotModified || nm.Body.Len() != 0 {
			t.Errorf("If-None-Match=%q: status=%d len=%d", inm, nm.Code, nm.Body.Len())
		}
		if nm.Header().Get("ETag") != etag || nm.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("304 headers missing: %+v", nm.Header())
		}
	}

	// Quoted comma inside If-None-Match must not match wildcard *.
	falseMatch := httptest.NewRecorder()
	fmReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/files/thumb?path=holiday.png&w=256", nil)
	fmReq.Header.Set("If-None-Match", `"foo,*,bar"`)
	h.ServeHTTP(falseMatch, fmReq)
	if falseMatch.Code != http.StatusOK {
		t.Errorf("If-None-Match with quoted comma+star returned %d, want 200", falseMatch.Code)
	}

	// Refusal cases: invalid width, unsupported files, .acasa-* paths, symlinks, dirs, missing, ENOTDIR.
	cases := []struct {
		url      string
		wantCode int
		wantErr  string
	}{
		{"/files/thumb", http.StatusBadRequest, "bad_request"},
		{"/files/thumb?path=holiday.png&w=0", http.StatusBadRequest, "bad_request"},
		{"/files/thumb?path=holiday.png&w=-5", http.StatusBadRequest, "bad_request"},
		{"/files/thumb?path=holiday.png&w=abc", http.StatusBadRequest, "bad_request"},
		{"/files/thumb?path=holiday.png&w=10001", http.StatusBadRequest, "bad_request"},
		{"/files/thumb?path=notes.txt", http.StatusUnsupportedMediaType, "no_thumbnail"},
		{"/files/thumb?path=xss.svg", http.StatusUnsupportedMediaType, "no_thumbnail"},
		{"/files/thumb?path=.acasa-secret/hidden.png", http.StatusUnprocessableEntity, "bad_name"},
		{"/files/thumb?path=link.png", http.StatusUnprocessableEntity, "not_a_file"},
		{"/files/thumb?path=sub", http.StatusUnprocessableEntity, "not_a_file"},
		{"/files/thumb?path=notes.txt/child.png", http.StatusUnprocessableEntity, "not_a_folder"},
		{"/files/thumb?path=missing.png", http.StatusNotFound, "not_found"},
	}
	for _, tc := range cases {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.url, nil))
		if rr.Code != tc.wantCode || !strings.Contains(rr.Body.String(), tc.wantErr) {
			t.Errorf("%s: status=%d body=%q, want %d %q", tc.url, rr.Code, rr.Body.String(), tc.wantCode, tc.wantErr)
		}
	}
}

func TestUploadAutoEnqueuesBackgroundThumbnail(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(t.TempDir(), "thumbs")
	// Prepare verified per-user upload staging folder.
	stageParent := filepath.Join(dir, ".acasa-uploads")
	if err := os.Mkdir(stageParent, 0o755); err != nil {
		t.Fatal(err)
	}
	stageUser := filepath.Join(stageParent, strconv.Itoa(os.Geteuid()))
	if err := os.Mkdir(stageUser, 0o700); err != nil {
		t.Fatal(err)
	}

	tree, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tree.Close() }()
	if err := tree.EnableThumbnails(cacheDir); err != nil {
		t.Fatal(err)
	}

	photo := makeTestPNG(t, 500, 300)
	h := Routes(tree)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/files/upload", bytes.NewReader(photo))
	req.Header.Set("Tus-Resumable", "1.0.0")
	req.Header.Set("Upload-Length", strconv.Itoa(len(photo)))
	req.Header.Set("Upload-Metadata", "path "+base64.StdEncoding.EncodeToString([]byte("uploaded.png")))
	req.Header.Set("Content-Type", "application/offset+octet-stream")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Non-media file must not be enqueued into background worker pool.
	if tree.EnqueueThumbnail("notes.txt", 0) {
		t.Fatal("EnqueueThumbnail returned true for non-media .txt file")
	}

	// Poll cacheDir directly so we prove the background worker rendered it
	// BEFORE calling tree.Thumbnail (eliminating any false-positive cache warm).
	deadline := time.Now().Add(5 * time.Second)
	cachedOnDisk := false
	for time.Now().Before(deadline) {
		_ = filepath.WalkDir(cacheDir, func(_ string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(d.Name(), ".jpg") {
				cachedOnDisk = true
			}
			return nil
		})
		if cachedOnDisk {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !cachedOnDisk {
		t.Fatal("background thumbnail file was not created in cacheDir after upload finished")
	}
	res, err := tree.Thumbnail(t.Context(), "uploaded.png", 0)
	if err != nil || !res.FromCache {
		t.Fatalf("first Thumbnail call after upload: fromCache=%v err=%v, want fromCache=true", res.FromCache, err)
	}
}

func TestClientStreamThumbAndHardening(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(t.TempDir(), "thumbs")
	if err := os.WriteFile(filepath.Join(dir, "pic.png"), makeTestPNG(t, 320, 240), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plain.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}

	tree, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tree.Close() }()
	if err := tree.EnableThumbnails(cacheDir); err != nil {
		t.Fatal(err)
	}

	sock := startThumbWorkerSocket(t, Routes(tree))
	client, err := NewClient(sock, WithExpectedPeerUIDs(uint32(os.Geteuid())))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	// Normal GET streams JPEG with strict headers.
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/files/thumb", nil)
	started, err := client.StreamThumb(t.Context(), rec, req, "pic.png", 128)
	if err != nil || !started || rec.Code != http.StatusOK {
		t.Fatalf("StreamThumb GET: started=%v err=%v status=%d", started, err, rec.Code)
	}
	if rec.Header().Get("Content-Type") != "image/jpeg" || rec.Header().Get("Content-Security-Policy") != sandboxCSP {
		t.Errorf("headers = %+v", rec.Header())
	}
	etag := rec.Header().Get("ETag")

	// 304 Not Modified via If-None-Match forwarding.
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/files/thumb", nil)
	req304.Header.Set("If-None-Match", etag)
	started, err = client.StreamThumb(t.Context(), rec304, req304, "pic.png", 128)
	if err != nil || !started || rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("StreamThumb 304: started=%v err=%v status=%d len=%d", started, err, rec304.Code, rec304.Body.Len())
	}

	// HEAD request succeeds without body.
	recHead := httptest.NewRecorder()
	reqHead := httptest.NewRequestWithContext(t.Context(), http.MethodHead, "/api/v1/files/thumb", nil)
	started, err = client.StreamThumb(t.Context(), recHead, reqHead, "pic.png", 128)
	if err != nil || !started || recHead.Code != http.StatusOK || recHead.Body.Len() != 0 {
		t.Fatalf("StreamThumb HEAD: started=%v err=%v status=%d len=%d", started, err, recHead.Code, recHead.Body.Len())
	}

	// Unsupported file returns typed ErrNoThumbnail with started == false for BOTH GET and HEAD.
	recNo := httptest.NewRecorder()
	started, err = client.StreamThumb(t.Context(), recNo, nil, "plain.txt", 128)
	if started || !errors.Is(err, ErrNoThumbnail) {
		t.Fatalf("StreamThumb GET plain.txt: started=%v err=%v, want false ErrNoThumbnail", started, err)
	}
	recHeadErr := httptest.NewRecorder()
	reqHeadErr := httptest.NewRequestWithContext(t.Context(), http.MethodHead, "/api/v1/files/thumb", nil)
	started, err = client.StreamThumb(t.Context(), recHeadErr, reqHeadErr, "plain.txt", 128)
	if started || !errors.Is(err, ErrNoThumbnail) {
		t.Fatalf("StreamThumb HEAD plain.txt: started=%v err=%v, want false ErrNoThumbnail", started, err)
	}
	if started, err := client.StreamThumb(t.Context(), httptest.NewRecorder(), nil, "pic.png", 10_001); started || !errors.Is(err, ErrBadName) {
		t.Fatalf("StreamThumb width > 10000: started=%v err=%v, want false ErrBadName", started, err)
	}
	// sanitizeETag rejects empty, unquoted, embedded quotes/commas, and control chars.
	for _, bad := range []string{"", `""`, "abc", `"a,b"`, `"a\"b"`, "\"a\x00b\""} {
		if got := sanitizeETag(bad); got != "" {
			t.Errorf("sanitizeETag(%q) = %q, want empty", bad, got)
		}
	}

	// Compromised worker returning HTML/SVG or oversized payload is rejected BEFORE headers commit.
	evilSock := startThumbWorkerSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("path") {
		case "evil.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<svg/>"))
		case "huge.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			w.WriteHeader(http.StatusOK)
			chunk := make([]byte, 1<<20)
			for range 9 {
				_, _ = w.Write(chunk)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	evilClient, err := NewClient(evilSock)
	if err != nil {
		t.Fatal(err)
	}
	defer evilClient.Close()

	for _, badPath := range []string{"evil.svg", "huge.jpg"} {
		rr := httptest.NewRecorder()
		started, err := evilClient.StreamThumb(context.Background(), rr, nil, badPath, 256)
		if started || err == nil {
			t.Errorf("evil %s: started=%v err=%v, want started=false and error", badPath, started, err)
		}
	}
}

func startThumbWorkerSocket(t *testing.T, handler http.Handler) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "worker.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return sock
}
