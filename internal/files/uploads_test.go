package files

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func tusMetaPath(p string) string {
	return "path " + base64.StdEncoding.EncodeToString([]byte(p))
}

func TestUploadTwoPartsResumeAfterRestartAndCreationWithUpload(t *testing.T) {
	dir := t.TempDir()
	tr1, err := Open(dir)
	must(t, err)
	h1 := Routes(tr1)

	// 1. Missing parent dir fails upfront with 404.
	wCreate := ask(t, h1, "POST", "/files/upload", "hell",
		"Tus-Resumable", "1.0.0",
		"Upload-Length", "10",
		"Upload-Metadata", tusMetaPath("docs/greeting.txt"),
		"Content-Type", "application/offset+octet-stream",
	)
	if wCreate.Code != http.StatusNotFound {
		t.Fatalf("missing parent dir should fail with 404, got %d %s", wCreate.Code, wCreate.Body.String())
	}
	must(t, tr1.MakeFolder("docs"))

	wCreate = ask(t, h1, "POST", "/files/upload", "hell",
		"Tus-Resumable", "1.0.0",
		"Upload-Length", "10",
		"Upload-Metadata", tusMetaPath("docs/greeting.txt"),
		"Content-Type", "application/offset+octet-stream",
	)
	if wCreate.Code != http.StatusCreated || wCreate.Header().Get("Upload-Offset") != "4" {
		t.Fatalf("POST /files/upload: %d offset=%q body=%s", wCreate.Code, wCreate.Header().Get("Upload-Offset"), wCreate.Body.String())
	}
	loc := wCreate.Header().Get("Location")
	if !strings.HasPrefix(loc, "/files/upload/") {
		t.Fatalf("bad Location: %q", loc)
	}
	must(t, tr1.Close())

	// 2. Reopen worker from scratch (simulating restart) and resume via HEAD + PATCH!
	tr2, err := Open(dir)
	must(t, err)
	t.Cleanup(func() { _ = tr2.Close() })
	h2 := Routes(tr2)

	wHead := ask(t, h2, "HEAD", loc, "", "Tus-Resumable", "1.0.0")
	if wHead.Code != http.StatusOK || wHead.Header().Get("Upload-Offset") != "4" || wHead.Header().Get("Upload-Length") != "10" {
		t.Fatalf("HEAD %s: %d offset=%q len=%q", loc, wHead.Code, wHead.Header().Get("Upload-Offset"), wHead.Header().Get("Upload-Length"))
	}

	// Wrong offset MUST fail with 409 offset_mismatch.
	wWrong := ask(t, h2, "PATCH", loc, "o",
		"Tus-Resumable", "1.0.0",
		"Upload-Offset", "0",
		"Content-Type", "application/offset+octet-stream",
	)
	if wWrong.Code != http.StatusConflict || !strings.Contains(wWrong.Body.String(), "offset_mismatch") {
		t.Fatalf("wrong offset got %d %s", wWrong.Code, wWrong.Body.String())
	}

	// Finish with remaining 6 bytes.
	wPatch := ask(t, h2, "PATCH", loc, "o_home",
		"Tus-Resumable", "1.0.0",
		"Upload-Offset", "4",
		"Content-Type", "application/offset+octet-stream",
	)
	if wPatch.Code != http.StatusNoContent || wPatch.Header().Get("Upload-Offset") != "10" {
		t.Fatalf("PATCH %s: %d offset=%q body=%s", loc, wPatch.Code, wPatch.Header().Get("Upload-Offset"), wPatch.Body.String())
	}

	got, err := os.ReadFile(dir + "/docs/greeting.txt")
	must(t, err)
	if string(got) != "hello_home" {
		t.Fatalf("content = %q, want hello_home", string(got))
	}

	// Single-request creation-with-upload completes immediately.
	wOne := ask(t, h2, "POST", "/files/upload", "instant",
		"Tus-Resumable", "1.0.0",
		"Upload-Length", "7",
		"Upload-Metadata", tusMetaPath("docs/instant.txt"),
		"Content-Type", "application/offset+octet-stream",
	)
	if wOne.Code != http.StatusCreated || wOne.Header().Get("Upload-Offset") != "7" {
		t.Fatalf("instant upload: %d %s", wOne.Code, wOne.Body.String())
	}
	got2, err := os.ReadFile(dir + "/docs/instant.txt")
	must(t, err)
	if string(got2) != "instant" {
		t.Fatalf("instant content = %q", string(got2))
	}
}

func TestUploadNameConflictKeepBothReplaceSymlinkRefusalAndIncompleteGuard(t *testing.T) {
	tr, dir := tree(t)
	h := Routes(tr)
	write(t, dir+"/photo.jpg", "original")

	// Create 6-byte upload targeting existing name; send only 3 bytes first.
	wCreate := ask(t, h, "POST", "/files/upload", "new",
		"Tus-Resumable", "1.0.0",
		"Upload-Length", "6",
		"Upload-Metadata", tusMetaPath("photo.jpg"),
		"Content-Type", "application/offset+octet-stream",
	)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", wCreate.Code, wCreate.Body.String())
	}
	loc := wCreate.Header().Get("Location")

	// Rule: "keep both" for an incomplete upload MUST be refused (never move partial file!).
	wEarly := ask(t, h, "POST", loc+"/finish", `{"to":"photo (2).jpg"}`)
	if wEarly.Code != http.StatusConflict || !strings.Contains(wEarly.Body.String(), "incomplete_upload") {
		t.Fatalf("early finish got %d %s, want 409 incomplete_upload", wEarly.Code, wEarly.Body.String())
	}
	if _, err := os.Stat(dir + "/photo (2).jpg"); !os.IsNotExist(err) {
		t.Fatal("incomplete upload moved into place!")
	}

	// Send final 3 bytes -> returns 409 name_taken, original file untouched!
	wFinal := ask(t, h, "PATCH", loc, "pic",
		"Tus-Resumable", "1.0.0",
		"Upload-Offset", "3",
		"Content-Type", "application/offset+octet-stream",
	)
	if wFinal.Code != http.StatusConflict || !strings.Contains(wFinal.Body.String(), "name_taken") {
		t.Fatalf("conflict finish got %d %s, want 409 name_taken", wFinal.Code, wFinal.Body.String())
	}
	orig, err := os.ReadFile(dir + "/photo.jpg")
	must(t, err)
	if string(orig) != "original" {
		t.Fatalf("original file overwritten: %q", string(orig))
	}

	// I2: Combining overrideDest ("to") + replace=true MUST be refused!
	wBadCombo := ask(t, h, "POST", loc+"/finish", `{"to":"other.jpg","replace":true}`)
	if wBadCombo.Code != http.StatusUnprocessableEntity {
		t.Fatalf("to+replace got %d, want 422", wBadCombo.Code)
	}

	// Keep both succeeds with the exact staged bytes!
	wKeep := ask(t, h, "POST", loc+"/finish", `{"to":"photo (2).jpg"}`)
	if wKeep.Code != http.StatusNoContent {
		t.Fatalf("keep both got %d %s", wKeep.Code, wKeep.Body.String())
	}
	kept, err := os.ReadFile(dir + "/photo (2).jpg")
	must(t, err)
	if string(kept) != "newpic" {
		t.Fatalf("kept content = %q, want newpic", string(kept))
	}

	// Explicit replace works for regular files, and REFUSES replacing symlinks or directories (I2)!
	wRepCreate := ask(t, h, "POST", "/files/upload", "replaced",
		"Tus-Resumable", "1.0.0",
		"Upload-Length", "8",
		"Upload-Metadata", tusMetaPath("photo.jpg"),
		"Content-Type", "application/offset+octet-stream",
	)
	if wRepCreate.Code != http.StatusConflict {
		t.Fatalf("replace conflict got %d", wRepCreate.Code)
	}
	repLoc := wRepCreate.Header().Get("Location")
	wRep := ask(t, h, "POST", repLoc+"/finish", `{"replace":true}`)
	if wRep.Code != http.StatusNoContent {
		t.Fatalf("explicit replace got %d %s", wRep.Code, wRep.Body.String())
	}
	replaced, err := os.ReadFile(dir + "/photo.jpg")
	must(t, err)
	if string(replaced) != "replaced" {
		t.Fatalf("replaced content = %q", string(replaced))
	}

	// Replace onto a symlink MUST be refused with ErrNotAFile (422)!
	must(t, os.Symlink("photo.jpg", dir+"/link.jpg"))
	wSymCreate := ask(t, h, "POST", "/files/upload", "abc",
		"Tus-Resumable", "1.0.0",
		"Upload-Length", "3",
		"Upload-Metadata", tusMetaPath("link.jpg"),
		"Content-Type", "application/offset+octet-stream",
	)
	if wSymCreate.Code != http.StatusConflict {
		t.Fatalf("symlink conflict got %d", wSymCreate.Code)
	}
	wSymRep := ask(t, h, "POST", wSymCreate.Header().Get("Location")+"/finish", `{"replace":true}`)
	if wSymRep.Code != http.StatusUnprocessableEntity {
		t.Fatalf("replace symlink got %d %s, want 422", wSymRep.Code, wSymRep.Body.String())
	}
}

// C1: Real httptest.NewServer preemption test with a genuinely stalled HTTP client
// (NO external pipe closer goroutine!).
func TestUploadRealHTTPPreemptionUnblocksStalledConnection(t *testing.T) {
	tr, dir := tree(t)
	srv := httptest.NewServer(Routes(tr))
	t.Cleanup(srv.Close)

	// Create 10-byte upload.
	reqCreate, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/files/upload", nil)
	must(t, err)
	reqCreate.Header.Set("Tus-Resumable", "1.0.0")
	reqCreate.Header.Set("Upload-Length", "10")
	reqCreate.Header.Set("Upload-Metadata", tusMetaPath("video.bin"))
	respCreate, err := srv.Client().Do(reqCreate)
	must(t, err)
	_ = respCreate.Body.Close()
	if respCreate.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d", respCreate.StatusCode)
	}
	loc := respCreate.Header.Get("Location")

	// Start stalled PATCH 1 writing 3 bytes then hanging indefinitely on pr.Read.
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close(); _ = pr.Close() })
	req1, err := http.NewRequestWithContext(t.Context(), http.MethodPatch, srv.URL+loc, pr)
	must(t, err)
	req1.Header.Set("Tus-Resumable", "1.0.0")
	req1.Header.Set("Upload-Offset", "0")
	req1.Header.Set("Content-Type", "application/offset+octet-stream")

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		resp, reqErr := srv.Client().Do(req1)
		if reqErr == nil {
			_ = resp.Body.Close()
		}
	}()

	// Write 3 bytes and wait until the server has flushed offset=3 and is blocked reading more.
	_, err = pw.Write([]byte("abc"))
	must(t, err)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := tr.UploadStatus(strings.TrimPrefix(loc, "/files/upload/"))
		if st.Offset == 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Send PATCH 2 from offset=3 WITHOUT ever closing pw!
	// SetReadDeadline preemption MUST unblock PATCH 1 and complete PATCH 2 cleanly!
	req2, err := http.NewRequestWithContext(t.Context(), http.MethodPatch, srv.URL+loc, strings.NewReader("defghij"))
	must(t, err)
	req2.Header.Set("Tus-Resumable", "1.0.0")
	req2.Header.Set("Upload-Offset", "3")
	req2.Header.Set("Content-Type", "application/offset+octet-stream")
	resp2, err := srv.Client().Do(req2)
	must(t, err)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusNoContent {
		t.Fatalf("preempting PATCH 2 status = %d, want 204", resp2.StatusCode)
	}

	got, err := os.ReadFile(dir + "/video.bin")
	must(t, err)
	if string(got) != "abcdefghij" {
		t.Fatalf("final file = %q, want abcdefghij", string(got))
	}
	_ = pw.Close()
	select {
	case <-firstDone:
	case <-time.After(3 * time.Second):
		t.Fatal("stalled PATCH 1 client did not exit")
	}
}

// C4: Oversized PATCH (both known Content-Length and chunked multi-buffer >64KiB)
// returns 413 upload_too_large and leaves staged file completely unchanged at expectedOffset!
func TestUploadOversizedChunkMutatesNothingAndZeroByteUploads(t *testing.T) {
	tr, dir := tree(t)
	h := Routes(tr)

	// Create 70 KiB upload, send 10 bytes first, then send an unknown-length 80 KiB chunk.
	info, err := tr.CreateUpload(t.Context(), "big.bin", 70*1024)
	must(t, err)
	_, err = tr.WriteUploadChunk(t.Context(), info.ID, 0, strings.NewReader("0123456789"))
	must(t, err)

	// Stream > 64 KiB + remaining via chunked reader (contentLen = -1) -> MUST truncate back to 10!
	oversized := bytes.NewReader(make([]byte, 80*1024))
	gotInfo, err := tr.WriteUploadChunk(t.Context(), info.ID, 10, oversized)
	wants(t, "oversized chunk", err, ErrUploadTooLarge)
	if gotInfo.Offset != 10 {
		t.Fatalf("offset after refused oversized write = %d, want 10", gotInfo.Offset)
	}
	st, err := tr.UploadStatus(info.ID)
	must(t, err)
	if st.Offset != 10 {
		t.Fatalf("on-disk staged file mutated to %d bytes after refusal, want 10", st.Offset)
	}

	// Zero-byte upload with empty body succeeds cleanly; with non-empty non-tus body returns 413 and leaves no orphan!
	wZeroBad := ask(t, h, "POST", "/files/upload", "extra",
		"Tus-Resumable", "1.0.0",
		"Upload-Length", "0",
		"Upload-Metadata", tusMetaPath("empty-bad.txt"),
	)
	if wZeroBad.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("zero-byte with body got %d %s, want 413", wZeroBad.Code, wZeroBad.Body.String())
	}
	wZeroOK := ask(t, h, "POST", "/files/upload", "",
		"Tus-Resumable", "1.0.0",
		"Upload-Length", "0",
		"Upload-Metadata", tusMetaPath("empty.txt"),
	)
	if wZeroOK.Code != http.StatusCreated {
		t.Fatalf("zero-byte upload got %d %s", wZeroOK.Code, wZeroOK.Body.String())
	}
	fi, err := os.Stat(dir + "/empty.txt")
	must(t, err)
	if fi.Size() != 0 {
		t.Fatalf("empty.txt size = %d", fi.Size())
	}
}

func TestUploadTwentyConcurrentOnlyOneWins(t *testing.T) {
	tr, _ := tree(t)
	var wins atomic.Int32
	var conflicts atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			info, err := tr.CreateUpload(t.Context(), "race.txt", 4)
			if err != nil {
				t.Errorf("CreateUpload: %v", err)
				return
			}
			_, err = tr.WriteUploadChunk(t.Context(), info.ID, 0, strings.NewReader("data"))
			switch {
			case err == nil:
				wins.Add(1)
			case errors.Is(err, ErrNameTaken):
				conflicts.Add(1)
			default:
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 || conflicts.Load() != 19 {
		t.Fatalf("wins=%d conflicts=%d, want 1 and 19", wins.Load(), conflicts.Load())
	}
}

func TestUploadSecurityStagingFreeSpaceTusProtocolAndCancel(t *testing.T) {
	// 1. Symlinked .acasa-uploads refused.
	tr1, dir1 := tree(t)
	outside := t.TempDir()
	must(t, os.Symlink(outside, dir1+"/"+uploadsDirName))
	wants(t, "symlink .acasa-uploads", func() error { _, err := tr1.CreateUpload(t.Context(), "a.txt", 5); return err }(), ErrNotPossible)

	// 2. Non-0700 .acasa-uploads/<uid> refused.
	tr2, dir2 := tree(t)
	uidDir := filepath.Join(dir2, uploadsDirName, strconv.Itoa(os.Geteuid()))
	must(t, os.MkdirAll(uidDir, 0o755))
	must(t, os.Chmod(uidDir, 0o755))
	wants(t, "0755 uid upload dir", func() error { _, err := tr2.CreateUpload(t.Context(), "a.txt", 5); return err }(), ErrNotPossible)

	// 3. Free space check refuses uploads larger than available space.
	tr3, dir3 := tree(t)
	origReserve := uploadFreeReserve
	uploadFreeReserve = ^uint64(0) / 2
	t.Cleanup(func() { uploadFreeReserve = origReserve })
	wants(t, "disk full", func() error { _, err := tr3.CreateUpload(t.Context(), "huge.bin", 1024); return err }(), ErrDiskFull)
	uploadFreeReserve = origReserve

	// 4. I4: Read-only destination folder fails immediately in CreateUpload!
	if os.Geteuid() != 0 {
		must(t, os.Mkdir(dir3+"/ro", 0o555))
		t.Cleanup(func() { _ = os.Chmod(dir3+"/ro", 0o755) })
		wants(t, "read-only dest", func() error { _, err := tr3.CreateUpload(t.Context(), "ro/a.txt", 10); return err }(), ErrNotAllowed)
	}

	// 5. OPTIONS on both /files/upload and /files/upload/{id}, HEAD empty body on 404,
	//    strict Content-Type, duplicate Upload-Metadata rejection, and DELETE cancellation.
	h := Routes(tr3)
	if wOpt := ask(t, h, "OPTIONS", "/files/upload", ""); wOpt.Code != http.StatusNoContent || wOpt.Header().Get("Tus-Version") != "1.0.0" {
		t.Fatalf("OPTIONS /files/upload got %d", wOpt.Code)
	}
	if wOptID := ask(t, h, "OPTIONS", "/files/upload/ABCDEFGH1234", ""); wOptID.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS /files/upload/{id} got %d", wOptID.Code)
	}
	wHead404 := ask(t, h, "HEAD", "/files/upload/MISSINGID1234", "", "Tus-Resumable", "1.0.0")
	if wHead404.Code != http.StatusNotFound || wHead404.Body.Len() != 0 {
		t.Fatalf("HEAD 404 got %d body=%q", wHead404.Code, wHead404.Body.String())
	}
	wDupMeta := ask(t, h, "POST", "/files/upload", "",
		"Tus-Resumable", "1.0.0",
		"Upload-Length", "5",
		"Upload-Metadata", tusMetaPath("a.txt")+","+tusMetaPath("b.txt"),
	)
	if wDupMeta.Code != http.StatusUnprocessableEntity {
		t.Fatalf("duplicate metadata key got %d, want 422", wDupMeta.Code)
	}

	wCreate := ask(t, h, "POST", "/files/upload", "",
		"Tus-Resumable", "1.0.0",
		"Upload-Length", "10",
		"Upload-Metadata", tusMetaPath("cancel.txt"),
	)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("create: %d", wCreate.Code)
	}
	loc := wCreate.Header().Get("Location")
	// Malformed Content-Type suffix MUST return 415!
	wBadCT := ask(t, h, "PATCH", loc, "abc",
		"Tus-Resumable", "1.0.0",
		"Upload-Offset", "0",
		"Content-Type", "application/offset+octet-stream-evil",
	)
	if wBadCT.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("bad Content-Type got %d, want 415", wBadCT.Code)
	}
	wDel := ask(t, h, "DELETE", loc, "", "Tus-Resumable", "1.0.0")
	if wDel.Code != http.StatusNoContent {
		t.Fatalf("DELETE %s: %d %s", loc, wDel.Code, wDel.Body.String())
	}
	wHead := ask(t, h, "HEAD", loc, "", "Tus-Resumable", "1.0.0")
	if wHead.Code != http.StatusNotFound {
		t.Fatalf("HEAD after DELETE got %d, want 404", wHead.Code)
	}

	// Missing Tus-Resumable header -> 412 Precondition Failed.
	wNoTus := ask(t, h, "POST", "/files/upload", "", "Upload-Length", "1")
	if wNoTus.Code != http.StatusPreconditionFailed {
		t.Fatalf("missing Tus-Resumable got %d, want 412", wNoTus.Code)
	}

	// Path traversal and .acasa-* destinations refused.
	for _, bad := range []string{"../escape.txt", ".acasa-uploads/x", "a/.acasa-trash/x", "bad\ufffd.txt"} {
		wants(t, "create "+bad, func() error { _, err := tr3.CreateUpload(t.Context(), bad, 1); return err }(), ErrBadName)
	}
}
