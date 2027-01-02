package hostd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/apps"
	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/catalogue/testsign"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/lists"
	"github.com/acasaorg/acasa/internal/platform"
)

type stubRuntime struct {
	mu          sync.Mutex
	pingErr     error
	dataRoot    string
	pullErr     error
	upErr       error
	stopErr     error
	portHeld    bool // until the network is gone. Docker does that after a power cut
	startErr    error
	downErr     error
	healthErr   error
	onHealth    func() error // instead of healthErr
	onStop      func()
	pullGate    chan struct{}
	pullStarted chan struct{}

	running      map[string]bool
	exists       map[string]bool
	calls        []string
	lastPullNev  bool
	images       []string // deleted ones
	imageErr     error
	lastResolved string
}

func newStubRuntime() *stubRuntime {
	return &stubRuntime{
		dataRoot: "/var/lib/docker",
		running:  map[string]bool{},
		exists:   map[string]bool{},
	}
}

func (r *stubRuntime) Ping(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pingErr
}

func (r *stubRuntime) DataRoot(context.Context) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dataRoot, nil
}

func (r *stubRuntime) Containers(_ context.Context, project string) ([]apps.ContainerStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pingErr != nil {
		return nil, r.pingErr
	}
	if !r.exists[project] {
		return nil, nil
	}
	state := "exited"
	if r.running[project] {
		state = "running"
	}
	return []apps.ContainerStatus{{Service: project, State: state, Status: state}}, nil
}

func (r *stubRuntime) Pull(ctx context.Context, _, project, file string) error {
	r.mu.Lock()
	r.calls = append(r.calls, "pull:"+project)
	r.lastResolved = file
	gate := r.pullGate
	started := r.pullStarted
	err := r.pullErr
	r.mu.Unlock()
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (r *stubRuntime) Up(_ context.Context, _, project, file string, pullNever bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "up:"+project)
	r.lastPullNev = pullNever
	r.lastResolved = file
	if r.upErr != nil {
		return r.upErr
	}
	if r.portHeld {
		return errors.New("port is already allocated")
	}
	r.exists[project] = true
	r.running[project] = true
	return nil
}

func (r *stubRuntime) Stop(_ context.Context, _, project, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "stop:"+project)
	if r.stopErr != nil {
		return r.stopErr
	}
	r.running[project] = false
	if r.onStop != nil {
		r.onStop()
	}
	return nil
}

func (r *stubRuntime) Start(_ context.Context, _, project, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "start:"+project)
	if r.startErr != nil {
		return r.startErr
	}
	if r.portHeld || !r.exists[project] {
		return errors.New("port is already allocated")
	}
	r.running[project] = true
	return nil
}

func (r *stubRuntime) RemoveImage(_ context.Context, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.imageErr == nil {
		r.images = append(r.images, name)
	}
	return r.imageErr
}

func (r *stubRuntime) Down(_ context.Context, _, project, _ string, _ bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "down:"+project)
	if r.downErr != nil {
		return r.downErr
	}
	delete(r.running, project)
	delete(r.exists, project)
	r.portHeld = false
	return nil
}

func (r *stubRuntime) HealthCheck(context.Context, uint16, string) error {
	if r.onHealth != nil {
		return r.onHealth()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.healthErr
}

// testAppsRoot creates a temp directory under ../../bin (gitignored, and with
// no leading-dot or /tmp segments so apps.Check accepts it unmodified).
func testAppsRoot(t *testing.T) string {
	t.Helper()
	binDir, err := filepath.Abs(filepath.Join("..", "..", "bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(binDir, "hostd-apps-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func setupAppServer(t *testing.T) (*Server, *stubRuntime, string, *time.Time) {
	t.Helper()
	root := testAppsRoot(t)
	hostDir := filepath.Join(root, "hostd")
	appsDir := filepath.Join(root, "apps")
	if err := os.MkdirAll(hostDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(appsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	code, err := CreateSetupCode(hostDir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	srv := New(hostDir, "v1.0.0", nil, nil)
	srv.now = func() time.Time { return now }
	if _, err := srv.ClaimServer(t.Context(), &hostdv1.ClaimServerRequest{
		SetupCode: code,
		AccountId: ana,
		Password:  anaPassword,
	}); err != nil {
		t.Fatal(err)
	}
	srv.ConfigureLists(&Lists{Folder: t.TempDir()})
	rt := newStubRuntime()
	srv.ConfigureApps(AppConfig{
		AppsDir:       appsDir,
		Runtime:       rt,
		CatalogueKeys: testsign.TrustedKeys(),
		AcasaPort:     func() uint16 { return 80 },
		CheckFolders:  func(apps.App) error { return nil },
		FreeSpace:     func(string) (uint64, error) { return 10 << 30, nil },
		SharesBlocks:  func(string) bool { return false },
		Listening:     func() []uint16 { return []uint16{22, 80} },
		SkipChown:     true,
	})
	return srv, rt, appsDir, &now
}

func uptimeKumaReq(t *testing.T, srv *Server, seq uint64, version string, compose string, now time.Time) *hostdv1.InstallAppRequest {
	t.Helper()
	if compose == "" {
		compose = `services:
  uptime-kuma:
    image: docker.io/louislam/uptime-kuma:2.5.13@sha256:d4cc60d8f4f2b103425ae4206ddbb2f2cc8f01b3280c7b9f9b4f1a5dc9eb279e
    restart: unless-stopped
    environment:
      UPTIME_KUMA_DB_TYPE: sqlite
    volumes:
      - ${APP_DATA}/data:/app/data
`
	}
	manifest := catalogue.AppManifest{
		ID:              "uptime-kuma",
		Name:            "Uptime Kuma",
		Description:     "Watches your websites and services.",
		Category:        "monitoring",
		Version:         version,
		Source:          "https://github.com/louislam/uptime-kuma",
		Maintainers:     []string{"acasa-test"},
		Web:             catalogue.WebEndpoint{Service: "uptime-kuma", Port: 3001},
		HealthCheck:     catalogue.HealthCheckSpec{Path: "/api/entry-page"},
		Data:            []string{"data"},
		MinimumMemoryMB: 256,
		GPU:             "none",
	}
	mRaw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	cRaw := []byte(compose)
	envRaw, err := testsign.SignRelease(seq, "uptime-kuma", version, mRaw, cRaw, now)
	if err != nil {
		t.Fatal(err)
	}
	gives(t, srv, lists.Apps, envRaw)
	return &hostdv1.InstallAppRequest{
		AppId:        "uptime-kuma",
		Version:      version,
		ManifestJson: mRaw,
		ComposeYaml:  cRaw,
	}
}

func errorReason(err error) (codes.Code, string) {
	if err == nil {
		return codes.OK, ""
	}
	st := status.Convert(err)
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			return st.Code(), info.GetReason()
		}
	}
	return st.Code(), ""
}

func TestAppLifecycleHappyPathAndDataPersistence(t *testing.T) {
	srv, rt, appsDir, now := setupAppServer(t)

	// Initial GetApp reports NOT_INSTALLED.
	got, err := srv.GetApp(t.Context(), &hostdv1.GetAppRequest{AppId: "uptime-kuma"})
	if err != nil || got.GetState() != hostdv1.AppState_APP_STATE_NOT_INSTALLED || !got.GetDockerAvailable() {
		t.Fatalf("initial GetApp = (%+v, %v)", got, err)
	}

	// InstallApp starts Uptime Kuma on 127.0.0.1:20000+.
	inst, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 1, "2.5.13", "", *now))
	if err != nil {
		t.Fatalf("InstallApp: %v", err)
	}
	if inst.GetHostPort() < uint32(firstAppHostPort) || inst.GetHostPort() > uint32(lastAppHostPort) {
		t.Fatalf("unexpected host_port %d", inst.GetHostPort())
	}

	// Write user marker file inside data folder.
	marker := filepath.Join(appsDir, "uptime-kuma", "data", "kuma.db")
	if err := os.WriteFile(marker, []byte("precious-data"), 0o600); err != nil {
		t.Fatal(err)
	}

	// StopApp stops containers without losing data.
	if _, err := srv.StopApp(t.Context(), &hostdv1.StopAppRequest{AppId: "uptime-kuma"}); err != nil {
		t.Fatalf("StopApp: %v", err)
	}
	got, err = srv.GetApp(t.Context(), &hostdv1.GetAppRequest{AppId: "uptime-kuma"})
	if err != nil || got.GetState() != hostdv1.AppState_APP_STATE_STOPPED || !got.GetEverFinished() {
		t.Fatalf("after StopApp: (%+v, %v)", got, err)
	}

	// Advance clock past catalogue expiry (30 days) — offline StartApp must still work with --pull never!
	*now = now.Add(30 * 24 * time.Hour)
	started, err := srv.StartApp(t.Context(), &hostdv1.StartAppRequest{AppId: "uptime-kuma"})
	if err != nil {
		t.Fatalf("offline StartApp: %v", err)
	}
	if started.GetHostPort() != inst.GetHostPort() || !rt.lastPullNev {
		t.Fatalf("StartApp port=%d pullNever=%v", started.GetHostPort(), rt.lastPullNev)
	}
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "precious-data" {
		t.Fatalf("marker after StartApp = (%q, %v)", data, err)
	}

	// RemoveApp(delete_data=false) keeps data intact.
	if _, err := srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: "uptime-kuma", DeleteData: false}); err != nil {
		t.Fatalf("RemoveApp(keep): %v", err)
	}
	got, err = srv.GetApp(t.Context(), &hostdv1.GetAppRequest{AppId: "uptime-kuma"})
	if err != nil || got.GetState() != hostdv1.AppState_APP_STATE_REMOVED {
		t.Fatalf("after RemoveApp(keep): (%+v, %v)", got, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("marker lost after RemoveApp(keep): %v", err)
	}

	// Reinstall different version over retained finished data is refused.
	if _, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 2, "2.6.0", "", *now)); err == nil {
		t.Fatal("expected VERSION_MISMATCH")
	} else if c, r := errorReason(err); c != codes.FailedPrecondition || r != "VERSION_MISMATCH" {
		t.Fatalf("got (%v, %q), want (FailedPrecondition, VERSION_MISMATCH)", c, r)
	}

	// Reinstall same version reuses retained data without emptying.
	if _, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 3, "2.5.13", "", *now)); err != nil {
		t.Fatalf("reinstall same version: %v", err)
	}
	data, err = os.ReadFile(marker)
	if err != nil || string(data) != "precious-data" {
		t.Fatalf("marker emptied on same-version reinstall: (%q, %v)", data, err)
	}

	// RemoveApp(delete_data=true) deletes /var/lib/acasa/apps/uptime-kuma cleanly.
	approveDeletion(t, srv)
	if _, err := srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: "uptime-kuma", DeleteData: true}); err != nil {
		t.Fatalf("RemoveApp(delete_data=true): %v", err)
	}
	if _, err := os.Lstat(filepath.Join(appsDir, "uptime-kuma")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("app dir still exists after delete_data=true: %v", err)
	}
	got, err = srv.GetApp(t.Context(), &hostdv1.GetAppRequest{AppId: "uptime-kuma"})
	if err != nil || got.GetState() != hostdv1.AppState_APP_STATE_NOT_INSTALLED {
		t.Fatalf("after delete_data=true: (%+v, %v)", got, err)
	}
}

func TestAppRefusalsPrivilegedSignatureRollbackAndBlocklist(t *testing.T) {
	srv, rt, _, now := setupAppServer(t)

	// Signed privileged app must be refused and never leak compose content.
	privCompose := `services:
  uptime-kuma:
    image: docker.io/louislam/uptime-kuma:2.5.13@sha256:d4cc60d8f4f2b103425ae4206ddbb2f2cc8f01b3280c7b9f9b4f1a5dc9eb279e
    privileged: true
    volumes:
      - ${APP_DATA}/data:/app/data
`
	_, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 5, "2.5.13", privCompose, *now))
	if c, r := errorReason(err); c != codes.PermissionDenied || r != "COMPOSE_EXCEPTION" {
		t.Fatalf("privileged app got (%v, %q, %v), want (PermissionDenied, COMPOSE_EXCEPTION)", c, r, err)
	}
	if strings.Contains(err.Error(), "uptime-kuma") {
		t.Errorf("refusal leaked compose service name: %v", err)
	}
	if len(rt.calls) != 0 {
		t.Fatalf("runtime should not have been called, got %v", rt.calls)
	}

	// Catalogue sequence rollback (seq 4 < persisted 5) must be refused.
	_, err = srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 4, "2.5.13", "", *now))
	if c, r := errorReason(err); c != codes.FailedPrecondition || r != "CATALOGUE_ROLLBACK" {
		t.Fatalf("rollback got (%v, %q), want (FailedPrecondition, CATALOGUE_ROLLBACK)", c, r)
	}

	// Tampered compose digest must be refused.
	bad := uptimeKumaReq(t, srv, 6, "2.5.13", "", *now)
	bad.ComposeYaml = append(bad.ComposeYaml, '\n')
	_, err = srv.InstallApp(t.Context(), bad)
	if c, r := errorReason(err); c != codes.FailedPrecondition || r != "DIGEST_MISMATCH" {
		t.Fatalf("tampered compose got (%v, %q), want (FailedPrecondition, DIGEST_MISMATCH)", c, r)
	}

	// Install valid version at seq 7, then receive seq 8 that blocks 2.5.13:
	// StartApp must now refuse to restart the newly blocked version.
	if _, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 7, "2.5.13", "", *now)); err != nil {
		t.Fatalf("InstallApp: %v", err)
	}
	if _, err := srv.StopApp(t.Context(), &hostdv1.StopAppRequest{AppId: "uptime-kuma"}); err != nil {
		t.Fatalf("StopApp: %v", err)
	}
	blockIdx := catalogue.Index{
		SchemaVersion: 1,
		Sequence:      8,
		IssuedAt:      now.UTC(),
		ExpiresAt:     now.UTC().Add(24 * time.Hour),
		BlockedVersions: map[string][]catalogue.BlockedVersion{
			"uptime-kuma": {{Version: "2.5.13", Reason: "critical bug"}},
		},
	}
	blockEnv, err := testsign.SignIndexJSON(blockIdx)
	if err != nil {
		t.Fatal(err)
	}
	req := uptimeKumaReq(t, srv, 8, "2.5.13", "", *now)
	gives(t, srv, lists.Apps, blockEnv)
	if _, err := srv.InstallApp(t.Context(), req); err == nil {
		t.Fatal("expected VERSION_BLOCKED on InstallApp")
	}
	_, err = srv.StartApp(t.Context(), &hostdv1.StartAppRequest{AppId: "uptime-kuma"})
	if c, r := errorReason(err); c != codes.FailedPrecondition || r != "VERSION_BLOCKED" {
		t.Fatalf("StartApp on blocked version got (%v, %q), want (FailedPrecondition, VERSION_BLOCKED)", c, r)
	}
}

func TestAppUnfinishedRetryAndDockerDownAndDiskFull(t *testing.T) {
	srv, rt, appsDir, now := setupAppServer(t)

	// Docker down: GetStatus works, InstallApp returns DOCKER_UNAVAILABLE.
	rt.pingErr = apps.ErrDockerUnavailable
	if _, err := srv.GetStatus(t.Context(), &hostdv1.GetStatusRequest{}); err != nil {
		t.Fatalf("GetStatus with Docker down: %v", err)
	}
	_, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 1, "2.5.13", "", *now))
	if c, r := errorReason(err); c != codes.Unavailable || r != "DOCKER_UNAVAILABLE" {
		t.Fatalf("Docker down got (%v, %q), want (Unavailable, DOCKER_UNAVAILABLE)", c, r)
	}
	rt.pingErr = nil

	// Full Docker disk refuses before touching app folder.
	srv.mu.Lock()
	srv.appCfg.FreeSpace = func(p string) (uint64, error) {
		if p == "/var/lib/docker" {
			return 100 << 20, nil
		}
		return 10 << 30, nil
	}
	srv.mu.Unlock()
	_, err = srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 2, "2.5.13", "", *now))
	if c, r := errorReason(err); c != codes.ResourceExhausted || r != "NO_SPACE" {
		t.Fatalf("full docker disk got (%v, %q), want (ResourceExhausted, NO_SPACE)", c, r)
	}
	srv.mu.Lock()
	srv.appCfg.FreeSpace = func(string) (uint64, error) { return 10 << 30, nil }
	srv.mu.Unlock()

	// Pull returning ErrNoSpace returns NO_SPACE.
	rt.pullErr = platform.ErrNoSpace
	_, err = srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 3, "2.5.13", "", *now))
	if c, r := errorReason(err); c != codes.ResourceExhausted || r != "NO_SPACE" {
		t.Fatalf("pull ENOSPC got (%v, %q), want (ResourceExhausted, NO_SPACE)", c, r)
	}
	rt.pullErr = nil

	// Health check failure leaves ever_finished=false; writing half-init file into data/
	// is safely emptied on retry.
	rt.healthErr = apps.ErrHealthCheckFailed
	_, err = srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 4, "2.5.13", "", *now))
	if c, r := errorReason(err); c != codes.DeadlineExceeded || r != "HEALTH_CHECK_FAILED" {
		t.Fatalf("health fail got (%v, %q), want (DeadlineExceeded, HEALTH_CHECK_FAILED)", c, r)
	}
	halfInit := filepath.Join(appsDir, "uptime-kuma", "data", "half-init.tmp")
	if err := os.WriteFile(halfInit, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}

	rt.healthErr = nil
	if _, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 5, "2.5.13", "", *now)); err != nil {
		t.Fatalf("retry after unfinished install: %v", err)
	}
	if _, err := os.Stat(halfInit); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("half-init file should have been cleared on unfinished retry, err=%v", err)
	}
}

func TestAppConcurrencyDoesNotBlockGetStatus(t *testing.T) {
	srv, rt, _, now := setupAppServer(t)
	rt.pullGate = make(chan struct{})
	rt.pullStarted = make(chan struct{}, 1)

	done := make(chan error, 1)
	go func() {
		_, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 1, "2.5.13", "", *now))
		done <- err
	}()

	select {
	case <-rt.pullStarted:
	case err := <-done:
		t.Fatalf("InstallApp exited before reaching Pull: %v", err)
	}

	// GetStatus must respond immediately while Pull is blocked.
	if _, err := srv.GetStatus(t.Context(), &hostdv1.GetStatusRequest{}); err != nil {
		t.Fatalf("GetStatus blocked or failed: %v", err)
	}

	// Second concurrent op on the same app must fail immediately with BUSY.
	_, err := srv.StopApp(t.Context(), &hostdv1.StopAppRequest{AppId: "uptime-kuma"})
	if c, r := errorReason(err); c != codes.Aborted || r != "BUSY" {
		t.Fatalf("concurrent StopApp got (%v, %q), want (Aborted, BUSY)", c, r)
	}

	close(rt.pullGate)
	if err := <-done; err != nil {
		t.Fatalf("InstallApp: %v", err)
	}
}

func TestAppReviewRegressionGuards(t *testing.T) {
	srv, rt, appsDir, now := setupAppServer(t)

	// 1. Oversized version rejected upfront before touching audit or catalogue.
	badVer := uptimeKumaReq(t, srv, 1, "2.5.13", "", *now)
	badVer.Version = strings.Repeat("1", 65)
	if _, err := srv.InstallApp(t.Context(), badVer); err == nil {
		t.Fatal("expected BAD_VERSION")
	} else if c, r := errorReason(err); c != codes.InvalidArgument || r != "BAD_VERSION" {
		t.Fatalf("oversized version got (%v, %q), want (InvalidArgument, BAD_VERSION)", c, r)
	}

	// 2. Refused privileged InstallApp must NOT touch apps.json or leak a port.
	privCompose := `services:
  uptime-kuma:
    image: docker.io/louislam/uptime-kuma:2.5.13@sha256:d4cc60d8f4f2b103425ae4206ddbb2f2cc8f01b3280c7b9f9b4f1a5dc9eb279e
    privileged: true
    volumes:
      - ${APP_DATA}/data:/app/data
`
	if _, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 1, "2.5.13", privCompose, *now)); err == nil {
		t.Fatal("expected COMPOSE_EXCEPTION")
	}
	if _, err := os.Stat(srv.appsStatePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused install should not create apps.json, err=%v", err)
	}

	// 3. Manifest extra port colliding with reserved server port (51820),
	// custom acasa port (8080), or live listener (5353) must be refused by apps.Check.
	srv.mu.Lock()
	srv.appCfg.AcasaPort = func() uint16 { return 8080 }
	srv.appCfg.Listening = func() []uint16 { return []uint16{22, 5353, 8080} }
	srv.mu.Unlock()
	for _, collidePort := range []int{51820, 8080, 5353} {
		m := catalogue.AppManifest{
			ID:              "uptime-kuma",
			Name:            "Uptime Kuma",
			Description:     "Watches your websites and services.",
			Category:        "monitoring",
			Version:         "2.5.13",
			Source:          "https://github.com/louislam/uptime-kuma",
			Maintainers:     []string{"acasa-test"},
			Web:             catalogue.WebEndpoint{Service: "uptime-kuma", Port: 3001},
			Ports:           []catalogue.ExtraPort{{Service: "uptime-kuma", Port: collidePort, Protocol: "udp", Purpose: "extra"}},
			HealthCheck:     catalogue.HealthCheckSpec{Path: "/api/entry-page"},
			Data:            []string{"data"},
			MinimumMemoryMB: 256,
			GPU:             "none",
		}
		mRaw, _ := json.Marshal(m)
		cRaw := []byte("services:\n  uptime-kuma:\n    image: docker.io/louislam/uptime-kuma:2.5.13@sha256:d4cc60d8f4f2b103425ae4206ddbb2f2cc8f01b3280c7b9f9b4f1a5dc9eb279e\n    volumes:\n      - ${APP_DATA}/data:/app/data\n")
		envRaw, err := testsign.SignRelease(2, "uptime-kuma", "2.5.13", mRaw, cRaw, *now)
		if err != nil {
			t.Fatal(err)
		}
		gives(t, srv, lists.Apps, envRaw)
		_, err = srv.InstallApp(t.Context(), &hostdv1.InstallAppRequest{
			AppId: "uptime-kuma", Version: "2.5.13", ManifestJson: mRaw, ComposeYaml: cRaw,
		})
		if c, r := errorReason(err); c != codes.InvalidArgument || r != "COMPOSE_PORT" {
			t.Fatalf("extra port %d collision got (%v, %q), want (InvalidArgument, COMPOSE_PORT)", collidePort, c, r)
		}
	}

	// 4. Persisted blocklist is enforced by InstallApp even if a newer index omits it.
	srv.mu.Lock()
	if err := srv.saveCatalogueSeenLocked(catalogueSeen{
		Format:      1,
		MinSequence: 5,
		Blocked:     map[string]map[string]string{"uptime-kuma": {"2.5.13": "withdrawn"}},
	}); err != nil {
		srv.mu.Unlock()
		t.Fatal(err)
	}
	srv.mu.Unlock()
	if _, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 6, "2.5.13", "", *now)); err == nil {
		t.Fatal("expected VERSION_BLOCKED from persisted blocklist")
	} else if c, r := errorReason(err); c != codes.FailedPrecondition || r != "VERSION_BLOCKED" {
		t.Fatalf("persisted blocklist got (%v, %q), want (FailedPrecondition, VERSION_BLOCKED)", c, r)
	}

	// Reset seen blocklist and install cleanly to test missing resolved.yaml & startup sweep.
	srv.mu.Lock()
	if err := srv.saveCatalogueSeenLocked(catalogueSeen{Format: 1, MinSequence: 6}); err != nil {
		srv.mu.Unlock()
		t.Fatal(err)
	}
	srv.mu.Unlock()
	if _, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 7, "2.5.13", "", *now)); err != nil {
		t.Fatalf("InstallApp: %v", err)
	}

	// 5. Missing resolved.yaml while containers are running must refuse StopApp and RemoveApp.
	resolvedPath := filepath.Join(appsDir, "uptime-kuma", ".acasa", "resolved.yaml")
	if err := os.Remove(resolvedPath); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.StopApp(t.Context(), &hostdv1.StopAppRequest{AppId: "uptime-kuma"}); err == nil {
		t.Fatal("expected APP_DATA_DAMAGED on StopApp with missing resolved.yaml")
	} else if c, r := errorReason(err); c != codes.FailedPrecondition || r != "APP_DATA_DAMAGED" {
		t.Fatalf("StopApp missing resolved.yaml got (%v, %q)", c, r)
	}
	approveDeletion(t, srv)
	if _, err := srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: "uptime-kuma", DeleteData: true}); err == nil {
		t.Fatal("expected APP_DATA_DAMAGED on RemoveApp with missing resolved.yaml")
	} else if c, r := errorReason(err); c != codes.FailedPrecondition || r != "APP_DATA_DAMAGED" {
		t.Fatalf("RemoveApp missing resolved.yaml got (%v, %q)", c, r)
	}
	_ = rt

	// 6. Startup sweep cleans .acasa-new-*, .acasa-rm-*, and .acasa-empty-*.
	leftovers := []string{
		filepath.Join(appsDir, ".acasa-new-uptime-kuma-abc"),
		filepath.Join(appsDir, ".acasa-rm-uptime-kuma-def"),
		filepath.Join(appsDir, "uptime-kuma", ".acasa-empty-data-ghi"),
	}
	for _, p := range leftovers {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	srv.sweepApps(t.Context())
	for _, p := range leftovers {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("startup sweep did not remove %s (err=%v)", p, err)
		}
	}
}

func TestListApps(t *testing.T) {
	srv, rt, appsDir, now := setupAppServer(t)
	list := func() []*hostdv1.GetAppResponse {
		t.Helper()
		out, err := srv.ListApps(t.Context(), &hostdv1.ListAppsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return out.GetApps()
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("an empty server has %v", got)
	}
	if _, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 1, "2.5.13", "", *now)); err != nil {
		t.Fatal(err)
	}
	// One that is just being made isn't an app, and a broken one doesn't hide the others.
	for _, folder := range []string{".acasa-new-other-x", "broken"} {
		if err := os.Mkdir(filepath.Join(appsDir, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got := list()
	if len(got) != 2 || got[0].GetAppId() != "broken" || got[0].GetState() != hostdv1.AppState_APP_STATE_DAMAGED {
		t.Fatalf("got %v", got)
	}
	if kuma := got[1]; kuma.GetState() != hostdv1.AppState_APP_STATE_RUNNING || !kuma.GetEverFinished() || kuma.GetRemoved() || kuma.GetInstalledAt() == nil {
		t.Errorf("got %v", kuma)
	}

	if _, err := srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: "broken"}); err != nil {
		t.Fatal(err)
	}
	if broken := list()[0]; !broken.GetRemoved() {
		t.Errorf("nobody knows that the broken one was removed: %v", broken)
	}
	if _, err := srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: "uptime-kuma"}); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.pingErr = errors.New("down")
	rt.mu.Unlock()
	if kuma := list()[1]; !kuma.GetRemoved() || kuma.GetState() != hostdv1.AppState_APP_STATE_DOCKER_UNAVAILABLE {
		t.Errorf("without Docker, nobody knows that it was removed: %v", kuma)
	}
}
