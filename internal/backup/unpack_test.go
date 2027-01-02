package backup

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

func packed(t *testing.T, entries ...tar.Header) []byte {
	t.Helper()
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	for _, h := range entries {
		text := "text of " + h.Name
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(text))
		}
		if h.Mode == 0 {
			h.Mode = 0o700
		}
		must(t, w.WriteHeader(&h))
		if h.Typeflag == tar.TypeReg {
			_, err := w.Write([]byte(text))
			must(t, err)
		}
	}
	must(t, w.Close())
	return out.Bytes()
}

var (
	top   = tar.Header{Typeflag: tar.TypeDir, Name: "./"}
	data  = tar.Header{Typeflag: tar.TypeDir, Name: "./data/"}
	file  = tar.Header{Typeflag: tar.TypeReg, Name: "./data/file"}
	again = tar.Header{Typeflag: tar.TypeLink, Name: "./data/again", Linkname: "./data/file"}
	link  = tar.Header{Typeflag: tar.TypeSymlink, Name: "./data/link", Linkname: "/etc"}
)

func TestNamesInAPreparedApp(t *testing.T) {
	t.Parallel()
	with := func(h tar.Header) []tar.Header { return []tar.Header{top, data, file, link, h} }
	regular := func(name string) tar.Header { return tar.Header{Typeflag: tar.TypeReg, Name: name} }
	for what, entries := range map[string][]tar.Header{
		"up":                     with(regular("./../x")),
		"up inside":              with(regular("./data/../../x")),
		"absolute":               with(regular("/etc/x")),
		"no point":               with(regular("./data/./x")),
		"twice":                  with(file),
		"a folder twice":         with(data),
		"a link, then a file":    with(regular("./data/link")),
		"through a link":         with(regular("./data/link/passwd")),
		"through a file":         with(regular("./data/file/x")),
		"without its folder":     with(regular("./more/x")),
		"a device":               with(tar.Header{Typeflag: tar.TypeBlock, Name: "./data/sda", Devmajor: 8}),
		"a terminal":             with(tar.Header{Typeflag: tar.TypeChar, Name: "./data/tty", Devmajor: 5}),
		"a hard link outside":    with(tar.Header{Typeflag: tar.TypeLink, Name: "./data/x", Linkname: "/etc/shadow"}),
		"a hard link up":         with(tar.Header{Typeflag: tar.TypeLink, Name: "./data/x", Linkname: "../x"}),
		"a hard link to nothing": with(tar.Header{Typeflag: tar.TypeLink, Name: "./data/x", Linkname: "./data/later"}),
		"setuid":                 with(tar.Header{Typeflag: tar.TypeReg, Name: "./data/su", Mode: 0o4755}),
		"setgid":                 with(tar.Header{Typeflag: tar.TypeDir, Name: "./data/g/", Mode: 0o2755}),
		"no folder first":        {file},
		"a link first":           {{Typeflag: tar.TypeSymlink, Name: "./", Linkname: "/etc"}},
		"nothing":                {},
	} {
		if err := checkNames(bytes.NewReader(packed(t, entries...))); !errors.Is(err, ErrStrangeApp) {
			t.Errorf("%s: %v", what, err)
		}
	}
	good := packed(t, top, data, file, again, link, tar.Header{Typeflag: tar.TypeFifo, Name: "./data/pipe"}, tar.Header{Typeflag: tar.TypeDir, Name: "./data/sticky/", Mode: 0o1777})
	must(t, checkNames(bytes.NewReader(good)))
	if err := checkNames(bytes.NewReader(good[:len(good)/2+100])); !errors.Is(err, ErrStrangeApp) {
		t.Errorf("half a file: %v", err)
	}
}

func TestBringApps(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	must(t, os.MkdirAll(s.Paths.Apps, 0o700))
	h := withApps(s, "kuma", "notes", "photos", "wiki")
	for id := range h.packed {
		h.packed[id] = packed(t, top, data, file, again, link)
	}
	h.packed["photos"] = packed(t, top, data, file, file)
	must(t, os.WriteFile(filepath.Join(s.Paths.Hostd, seenFile), []byte(`{"format":1,"blocked":{"kuma":{"2.0":"bad","1.0":"bad"}}}`), 0o600))
	p := newPlace(t, s)
	made, err := s.Make(t.Context(), p)
	must(t, err)
	good, err := s.Fetch(t.Context(), p, made.Snapshot, filepath.Join(t.TempDir(), "acasa.db"))
	must(t, err)

	must(t, os.Mkdir(filepath.Join(s.Paths.Apps, "wiki"), 0o700))
	back, here, err := s.Returning(good.Set)
	must(t, err)
	if len(back) != 3 || len(here) != 1 || here[0].ID != "wiki" {
		t.Errorf("back %v, here %v", back, here)
	}

	must(t, os.Mkdir(hostd.RestoredApp(s.Paths.Apps, "old"), 0o700)) // a power cut while unpacking
	h.fails["notes"] = []error{refusal("DIGEST_MISMATCH")}
	refused, err := s.BringApps(t.Context(), p, good, back, "this")
	must(t, err)
	nothingLeft(t, s)
	if len(refused) != 2 || refused[0].Error() != "notes (DIGEST_MISMATCH)" || refused[1].App != "photos" || !errors.Is(refused[1].Err, ErrStrangeApp) {
		t.Errorf("refused: %v", refused)
	}
	if len(h.expected) != 1 {
		t.Fatalf("acasa-hostd got %v", h.expected)
	}
	if in := h.expected[0]; in.GetAppId() != "kuma" || in.GetVersion() != "2.5.13" || in.GetHostPort() != 20001 || in.GetRestoreId() != "this" ||
		in.GetState() != hostdv1.AppState_APP_STATE_RUNNING || !slices.Equal(in.GetBlockedVersions(), []string{"1.0", "2.0"}) {
		t.Errorf("acasa-hostd got %v", in)
	}
	if text, err := os.ReadFile(filepath.Join(hostd.RestoredApp(s.Paths.Apps, "kuma"), "data/again")); err != nil || string(text) != "text of ./data/file" {
		t.Errorf("unpacked %q, %v", text, err)
	}
	left, err := os.ReadDir(s.Paths.Apps)
	must(t, err)
	if len(left) != 2 { // kuma and wiki
		t.Errorf("left: %v", left)
	}
	if back, here, err := s.Returning(good.Set); err != nil || len(back) != 2 || len(here) != 2 {
		t.Errorf("afterwards, back %v, here %v, %v", back, here, err)
	}

	// Until acasa-hostd has looked, there is no other restore. And no backup at all
	// before the app is back.
	wants(t, "another restore", s.MayRestore(), ErrUnseen)
	h.list[0].State = hostdv1.AppState_APP_STATE_RESTORING
	_, err = s.Make(t.Context(), p)
	wants(t, "a backup", err, ErrRestoring)
	now, docker, err := s.Look(t.Context())
	if err != nil || docker || now["kuma"] != "" || now["notes"] != Runs {
		t.Errorf("it looks like %v, %v, %v", now, docker, err)
	}
}

func TestBlockedInAPreparedBackup(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), seenFile)
	if got, err := blockedIn(path); err != nil || got != nil {
		t.Errorf("without one: %v, %v", got, err)
	}
	must(t, os.WriteFile(path, []byte(`{"blocked":[]}`), 0o600))
	_, err := blockedIn(path)
	wants(t, "another shape", err, ErrDamaged)
	if got := (&RefusedError{"kuma", status.Error(5, "x")}).Error(); !strings.HasPrefix(got, "kuma (") {
		t.Errorf("it says %q", got)
	}
}
