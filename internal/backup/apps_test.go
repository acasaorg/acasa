package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/backup/report"
	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

// fakeHost packs what it is told.
type fakeHost struct {
	paths   string // hostd's folder
	list    []*hostdv1.GetAppResponse
	listErr error
	packed  map[string][]byte
	fails   map[string][]error // one for each try
	tries   int

	expected []*hostdv1.ExpectAppRequest
}

func (h *fakeHost) ListApps(context.Context, *hostdv1.ListAppsRequest, ...grpc.CallOption) (*hostdv1.ListAppsResponse, error) {
	return &hostdv1.ListAppsResponse{Apps: h.list}, h.listErr
}

func (h *fakeHost) PackApp(_ context.Context, in *hostdv1.PackAppRequest, _ ...grpc.CallOption) (*hostdv1.PackAppResponse, error) {
	h.tries++
	id := in.GetAppId()
	if errs := h.fails[id]; len(errs) > 0 {
		h.fails[id] = errs[1:]
		return nil, errs[0]
	}
	to := hostd.PackedApp(h.paths, id)
	err := errors.Join(os.MkdirAll(filepath.Dir(to), 0o700), os.WriteFile(to, h.packed[id], 0o600))
	return &hostdv1.PackAppResponse{Version: "2.5.13", HostPort: 20001, State: hostdv1.AppState_APP_STATE_RUNNING}, err
}

// ExpectApp writes the record, as acasa-hostd does.
func (h *fakeHost) ExpectApp(_ context.Context, in *hostdv1.ExpectAppRequest, _ ...grpc.CallOption) (*hostdv1.ExpectAppResponse, error) {
	if errs := h.fails[in.GetAppId()]; len(errs) > 0 {
		h.fails[in.GetAppId()] = errs[1:]
		return nil, errs[0]
	}
	h.expected = append(h.expected, in)
	to := hostd.RestoreRecord(h.paths, in.GetAppId())
	return &hostdv1.ExpectAppResponse{}, errors.Join(os.MkdirAll(filepath.Dir(to), 0o700),
		os.WriteFile(to, []byte(`{"app":"`+in.GetAppId()+`","version":"`+in.GetVersion()+`"}`), 0o600))
}

func refusal(reason string) error {
	st, err := status.New(codes.Aborted, "no").WithDetails(&errdetails.ErrorInfo{Reason: reason})
	if err != nil {
		panic(err)
	}
	return st.Err()
}

func withApps(s *Server, ids ...string) *fakeHost {
	h := &fakeHost{paths: s.Paths.Hostd, packed: map[string][]byte{}, fails: map[string][]error{}}
	for _, id := range ids {
		named := file
		named.Name = "./data/" + strings.Repeat(id, 20)
		h.packed[id] = packed(top, data, named)
		h.list = append(h.list, &hostdv1.GetAppResponse{AppId: id, EverFinished: true, State: hostdv1.AppState_APP_STATE_RUNNING})
	}
	s.busy = 40 * time.Millisecond
	s.hostd = func() (host, func() error, error) { return h, func() error { return nil }, nil }
	return h
}

func TestAppsInABackup(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	h := withApps(s, "kuma", "notes", "photos")
	h.list = append(h.list, &hostdv1.GetAppResponse{AppId: "half", State: hostdv1.AppState_APP_STATE_UNFINISHED})
	h.fails["notes"] = []error{refusal("BUSY"), refusal("BUSY")}
	h.fails["photos"] = []error{refusal("APP_NOT_INSTALLED")}
	must(t, os.WriteFile(filepath.Join(s.Paths.Hostd, seenFile), []byte(`{"format":1}`), 0o600))
	p := newPlace(t, s)
	must(t, s.Use(p))
	good, err := s.Run(t.Context())
	must(t, err)
	nothingLeft(t, s)
	want := []App{{ID: "kuma", Version: "2.5.13", HostPort: 20001, State: AppRuns}, {ID: "notes", Version: "2.5.13", HostPort: 20001, State: AppRuns}}
	if !slices.Equal(good.Set.Apps, want) {
		t.Errorf("the set has %+v", good.Set.Apps)
	}
	var out bytes.Buffer
	must(t, s.read(t.Context(), p, good.Snapshot, "app-kuma.tar", &out, 1<<20))
	if !bytes.Equal(out.Bytes(), h.packed["kuma"]) {
		t.Error("the backup has something else")
	}
	if left, err := os.ReadDir(filepath.Join(s.Paths.Hostd, "packed")); err != nil || len(left) > 0 {
		t.Errorf("left behind: %v, %v", left, err)
	}
	if got, err := s.Test(t.Context(), p, good.Snapshot); err != nil || len(got.Set.Apps) != 2 {
		t.Errorf("tested again: %+v, %v", got.Set.Apps, err)
	}
	if past, err := s.history(p); err != nil || past.Apps["app-kuma.tar"] != int64(len(h.packed["kuma"])) {
		t.Errorf("the next backup doesn't know the sizes: %+v, %v", past, err)
	}
}

func TestMissingApps(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	h := withApps(s, "kuma", "notes")
	p := newPlace(t, s)
	must(t, s.Use(p))

	h.fails["kuma"] = []error{refusal("NO_SPACE")}
	good, err := s.Run(t.Context())
	var missing *MissingError
	if !errors.As(err, &missing) || !strings.Contains(err.Error(), "kuma (NO_SPACE)") || good.Snapshot == "" {
		t.Errorf("got %v", err)
	}
	if r := reported(t, s); r.Problem != report.Apps || r.Good != 1 || !slices.Equal(r.MissingApps, []string{"kuma"}) || r.LastGood.IsZero() {
		t.Errorf("without an app: %+v", r)
	}
	if got := good.Set.Apps; len(got) != 2 || got[0] != (App{ID: "kuma", Missing: "NO_SPACE"}) || got[1].State != AppRuns {
		t.Errorf("the set has %+v", got)
	}

	// An app that stays busy.
	h.fails["notes"] = slices.Repeat([]error{refusal("BUSY")}, 1000)
	if _, err = s.Run(t.Context()); !errors.As(err, &missing) || missing.Apps[0].Missing != "BUSY" {
		t.Errorf("busy for too long: %v", err)
	}

	h.fails, h.listErr = nil, status.Error(codes.Unavailable, "gone")
	if _, err = s.Run(t.Context()); !errors.As(err, &missing) || missing.Apps[0].ID != allApps {
		t.Errorf("without acasa-hostd: %v", err)
	}
	h.listErr = nil
	_, err = s.Run(t.Context())
	must(t, err)
	if r := reported(t, s); r.Problem != "" || r.MissingApps != nil || r.Good != 4 {
		t.Errorf("all apps again: %+v", r)
	}
}

func TestPreparedApps(t *testing.T) {
	t.Parallel()
	sum := strings.Repeat("a", 64)
	parse := func(apps []App, files ...string) error {
		set := Set{Format: format, ID: rand.Text(), Apps: apps, Files: []File{{databaseFile, 1, sum}}}
		for _, f := range files {
			set.Files = append(set.Files, File{f, 1, sum})
		}
		text, err := json.Marshal(set)
		must(t, err)
		_, err = parseSet(text)
		return err
	}
	kuma := App{ID: "kuma", Version: "2.5.13", State: AppRuns}
	must(t, parse([]App{kuma, {ID: "notes", Missing: "BUSY"}}, "app-kuma.tar", seenFile))
	change := func(do func(a *App)) []App { a := kuma; do(&a); return []App{a} }
	for what, err := range map[string]error{
		"no file":         parse([]App{kuma}),
		"no app":          parse(nil, "app-kuma.tar"),
		"twice":           parse([]App{kuma, kuma}, "app-kuma.tar"),
		"missing and not": parse(change(func(a *App) { a.Missing = "BUSY" }), "app-kuma.tar"),
		"a bad ID":        parse(change(func(a *App) { a.ID = "../kuma" }), "app-../kuma.tar"),
		"a bad version":   parse(change(func(a *App) { a.Version = "../1" }), "app-kuma.tar"),
		"a bad state":     parse(change(func(a *App) { a.State = "flying" }), "app-kuma.tar"),
		"a bad reason":    parse([]App{{ID: "kuma", Missing: "\x1b[2J"}}),
	} {
		wants(t, what, err, ErrDamaged)
	}
}
