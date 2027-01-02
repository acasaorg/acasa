// Package storetest stands in for acasa-hostd and the website in the tests of the store.
package storetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/catalogue/testsign"
	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

// Host keeps apps in memory, and nothing runs.
type Host struct {
	hostdv1.HostServiceClient
	Slow time.Duration // how long InstallApp takes

	mu    sync.Mutex
	apps  map[string]*hostdv1.GetAppResponse
	fails map[string][]error
	calls []string
}

// Refuse is an error of acasa-hostd with this reason.
func Refuse(reason string) error {
	st, err := status.New(codes.FailedPrecondition, "refused").WithDetails(&errdetails.ErrorInfo{Reason: reason})
	if err != nil {
		panic(err)
	}
	return st.Err()
}

// Put sets how an app is.
func (h *Host) Put(app *hostdv1.GetAppResponse) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.apps == nil {
		h.apps = map[string]*hostdv1.GetAppResponse{}
	}
	h.apps[app.GetAppId()] = app
}

// Fail makes the next calls of this name fail, one after the other.
func (h *Host) Fail(call string, errs ...error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fails == nil {
		h.fails = map[string][]error{}
	}
	h.fails[call] = append(h.fails[call], errs...)
}

// Calls returns what changed something, in order, and forgets it.
func (h *Host) Calls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	calls := h.calls
	h.calls = nil
	return calls
}

func (h *Host) next(call string) error {
	if call != "list" {
		h.calls = append(h.calls, call)
	}
	if errs := h.fails[call]; len(errs) > 0 {
		h.fails[call] = errs[1:]
		return errs[0]
	}
	return nil
}

// ListApps implements the contract.
func (h *Host) ListApps(context.Context, *hostdv1.ListAppsRequest, ...grpc.CallOption) (*hostdv1.ListAppsResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.next("list"); err != nil {
		return nil, err
	}
	out := &hostdv1.ListAppsResponse{}
	for _, id := range slices.Sorted(maps.Keys(h.apps)) {
		out.Apps = append(out.Apps, h.apps[id])
	}
	return out, nil
}

// InstallApp implements the contract.
func (h *Host) InstallApp(_ context.Context, in *hostdv1.InstallAppRequest, _ ...grpc.CallOption) (*hostdv1.InstallAppResponse, error) {
	time.Sleep(h.Slow)
	h.mu.Lock()
	err := h.next("install")
	h.mu.Unlock()
	if err != nil {
		return nil, err
	}
	h.Put(&hostdv1.GetAppResponse{AppId: in.GetAppId(), Version: in.GetVersion(), EverFinished: true, State: hostdv1.AppState_APP_STATE_RUNNING})
	return &hostdv1.InstallAppResponse{}, nil
}

// StartApp implements the contract.
func (h *Host) StartApp(_ context.Context, in *hostdv1.StartAppRequest, _ ...grpc.CallOption) (*hostdv1.StartAppResponse, error) {
	return &hostdv1.StartAppResponse{}, h.change("start", in.GetAppId(), hostdv1.AppState_APP_STATE_RUNNING, false)
}

// StopApp implements the contract.
func (h *Host) StopApp(_ context.Context, in *hostdv1.StopAppRequest, _ ...grpc.CallOption) (*hostdv1.StopAppResponse, error) {
	return &hostdv1.StopAppResponse{}, h.change("stop", in.GetAppId(), hostdv1.AppState_APP_STATE_STOPPED, false)
}

// RemoveApp implements the contract. It refuses to delete data, because the store never asks for that.
func (h *Host) RemoveApp(_ context.Context, in *hostdv1.RemoveAppRequest, _ ...grpc.CallOption) (*hostdv1.RemoveAppResponse, error) {
	if in.GetDeleteData() {
		return nil, Refuse("DELETES_DATA")
	}
	return &hostdv1.RemoveAppResponse{}, h.change("remove", in.GetAppId(), hostdv1.AppState_APP_STATE_REMOVED, true)
}

func (h *Host) change(call, id string, state hostdv1.AppState, removed bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.next(call); err != nil {
		return err
	}
	app := h.apps[id]
	h.apps[id] = &hostdv1.GetAppResponse{AppId: id, Version: app.GetVersion(), EverFinished: app.GetEverFinished(), State: state, Removed: removed}
	return nil
}

// Site is a website with the signed files of apps.
type Site struct {
	mu    sync.Mutex
	files map[string][]byte
	URL   string
}

// NewSite signs these versions, by the ID of the app.
func NewSite(t testing.TB, now time.Time, versions map[string]string) *Site {
	t.Helper()
	s := &Site{files: map[string][]byte{}}
	s.Sign(t, 1, now, versions)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		file, ok := s.files[r.URL.Path]
		s.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(file)
	}))
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

// Source is the one that acasad asks.
func (s *Site) Source() channel.Source {
	return channel.Source{Site: s.URL, Key: testsign.TrustedKeys()[testsign.KeyID]}
}

// Set replaces a file, and nil takes it away.
func (s *Site) Set(path string, file []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if file == nil {
		delete(s.files, path)
		return
	}
	s.files[path] = file
}

// Sign makes a new list.
func (s *Site) Sign(t testing.TB, number uint64, now time.Time, versions map[string]string) {
	t.Helper()
	index := catalogue.Index{SchemaVersion: 1, Sequence: number, IssuedAt: now, ExpiresAt: now.Add(7 * 24 * time.Hour)}
	for _, id := range slices.Sorted(maps.Keys(versions)) {
		version := versions[id]
		manifest, err := json.Marshal(catalogue.AppManifest{
			ID: id, Name: id, Description: "An app for a test.", Category: "tools", Version: version,
			Source: "https://example.com/" + id, Maintainers: []string{"acasa-test"},
			Web: catalogue.WebEndpoint{Service: "web", Port: 3001}, HealthCheck: catalogue.HealthCheckSpec{Path: "/"},
			Data: []string{"data"}, MinimumMemoryMB: 64, GPU: "none",
		})
		if err != nil {
			t.Fatal(err)
		}
		compose := []byte("services:\n  web:\n    image: docker.io/library/web:1@sha256:d4cc60d8f4f2b103425ae4206ddbb2f2cc8f01b3280c7b9f9b4f1a5dc9eb279e\n")
		s.Set("/apps/"+id+"/"+version+"/manifest.json", manifest)
		s.Set("/apps/"+id+"/"+version+"/compose.yaml", compose)
		index.Apps = append(index.Apps, catalogue.AppIndexEntry{ID: id, Versions: []catalogue.ReleaseEntry{{
			Version: version, ManifestSHA256: sum(manifest), ComposeSHA256: sum(compose), RolloutStage: catalogue.StageFull, ReleasedAt: now,
		}}})
	}
	signed, err := testsign.SignIndexJSON(index)
	if err != nil {
		t.Fatal(err)
	}
	s.Set("/apps/index.json", signed)
}

func sum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}
