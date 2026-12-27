package files

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// uploadFiles returns what is in the folders for uploads.
func uploadFiles(t *testing.T, dir string) []string {
	t.Helper()
	found, err := filepath.Glob(dir + "/" + uploadsDirName + "/*/*")
	must(t, err)
	return found
}

func makeOld(t *testing.T, files []string, age time.Duration) {
	t.Helper()
	for _, f := range files {
		must(t, os.Chtimes(f, time.Now().Add(-age), time.Now().Add(-age)))
	}
}

func TestOldUploadsDontBlockNewOnes(t *testing.T) {
	tr, dir := tree(t)
	first := ""
	for i := range maxActiveUploads {
		up, err := tr.CreateUpload(t.Context(), "film", 5)
		must(t, err)
		if i == 0 {
			first = up.ID
			_, err = tr.WriteUploadChunk(t.Context(), up.ID, 0, strings.NewReader("abc"))
			must(t, err)
		}
	}
	_, err := tr.CreateUpload(t.Context(), "film", 5)
	wants(t, "one more", err, ErrTooManyUploads)

	makeOld(t, uploadFiles(t, dir), 365*24*time.Hour)
	// Somebody has sent something for this one since, so it stays.
	_, err = tr.WriteUploadChunk(t.Context(), first, 3, strings.NewReader("d"))
	must(t, err)
	must(t, tr.Close())
	tr, err = Open(dir)
	must(t, err)
	t.Cleanup(func() { _ = tr.Close() })
	up, err := tr.CreateUpload(t.Context(), "film", 5)
	must(t, err)
	open, err := tr.ListUploads(t.Context())
	must(t, err)
	if len(open) != 2 || open[0].ID != first && open[1].ID != first || open[0].ID != up.ID && open[1].ID != up.ID {
		t.Errorf("open uploads: %+v", open)
	}
	if left := uploadFiles(t, dir); len(left) != 4 {
		t.Errorf("left: %q", left)
	}
}

func TestTidyKeepsWhatIsInUse(t *testing.T) {
	tr, dir := tree(t)
	must(t, tr.Tidy(t.Context())) // nothing there yet
	busy, err := tr.CreateUpload(t.Context(), "busy", 5)
	must(t, err)
	_, err = tr.CreateUpload(t.Context(), "old", 5)
	must(t, err)
	makeOld(t, uploadFiles(t, dir), uploadRetention+time.Hour)
	young, err := tr.CreateUpload(t.Context(), "young", 5)
	must(t, err)
	// A crash can leave a part without a description.
	orphan := filepath.Dir(uploadFiles(t, dir)[0]) + "/ORPHAN123.part"
	write(t, orphan, "abc")
	makeOld(t, []string{orphan}, uploadRetention+time.Hour)

	body, send := io.Pipe()
	done := make(chan error)
	go func() { _, err := tr.WriteUploadChunk(t.Context(), busy.ID, 0, body); done <- err }()
	_, err = send.Write([]byte("abc"))
	must(t, err)
	makeOld(t, []string{filepath.Dir(orphan) + "/" + busy.ID + ".part"}, uploadRetention+time.Hour)
	must(t, tr.Tidy(t.Context()))
	_, err = send.Write([]byte("de"))
	must(t, err)
	must(t, send.Close())
	must(t, <-done)
	reads(t, dir+"/busy", "abcde")

	open, err := tr.ListUploads(t.Context())
	must(t, err)
	if len(open) != 1 || open[0].ID != young.ID || len(uploadFiles(t, dir)) != 2 {
		t.Errorf("open: %+v, files: %q", open, uploadFiles(t, dir))
	}
}

// The answer to the last part can get lost. Asking again must not look like a failed upload.
func TestAFinishedUploadIsRemembered(t *testing.T) {
	tr, dir := tree(t)
	h := Routes(tr)
	up, err := tr.CreateUpload(t.Context(), "letter", 4)
	must(t, err)
	_, err = tr.WriteUploadChunk(t.Context(), up.ID, 0, strings.NewReader("Dear"))
	must(t, err)

	info, err := tr.UploadStatus(up.ID)
	if err != nil || !info.Finished || info.Offset != 4 {
		t.Errorf("status: %+v, %v", info, err)
	}
	_, err = tr.WriteUploadChunk(t.Context(), up.ID, 4, strings.NewReader(""))
	must(t, err)
	_, err = tr.WriteUploadChunk(t.Context(), up.ID, 0, strings.NewReader("Dear"))
	wants(t, "the same bytes again", err, ErrOffsetMismatch)
	_, err = tr.FinishUpload(t.Context(), up.ID, "", false)
	must(t, err)
	_, err = tr.FinishUpload(t.Context(), up.ID, "another", false)
	wants(t, "another name", err, ErrNotFound)
	if open := ask(t, h, "GET", "/files/upload", "").Body.String(); open != "{\"uploads\":[]}\n" {
		t.Errorf("open uploads: %s", open)
	}
	reads(t, dir+"/letter", "Dear")
}

func TestAnUploadHasTheRightsOfItsFolder(t *testing.T) {
	tr, dir := tree(t)
	must(t, os.Mkdir(dir+"/shared", 0o755))
	must(t, os.Chmod(dir+"/shared", 0o770|os.ModeSetgid))
	must(t, os.Mkdir(dir+"/listed", 0o755))
	want := map[string]os.FileMode{"shared": 0o660}
	if err := unix.Setxattr(dir+"/listed", "system.posix_acl_access", accessList(), 0); err == nil {
		want["listed"] = 0o600
	}
	for folder, mode := range want {
		up, err := tr.CreateUpload(t.Context(), folder+"/film", 1)
		must(t, err)
		_, err = tr.WriteUploadChunk(t.Context(), up.ID, 0, strings.NewReader("x"))
		must(t, err)
		info, err := os.Stat(dir + "/" + folder + "/film")
		must(t, err)
		if info.Mode() != mode {
			t.Errorf("%s: %v, want %v", folder, info.Mode(), mode)
		}
	}
}
