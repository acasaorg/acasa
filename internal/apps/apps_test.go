package apps

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestResolveAndVerifySpike1GoodAnd17BadCases(t *testing.T) {
	t.Parallel()

	goodYAML := `name: demo
services:
  web:
    image: busybox:1.38
    command: ["sh", "-c", "printf '%s|%s|%s' \"$$A\" \"$$B\" \"$$E\" > /data/seen; exec sleep 600"]
    environment: {A: "costs $$5", B: "$${EVIL:-/etc}", E: "${APP_MODE}"}
    labels: {"k$$ey": "v$$w"}
    volumes: ["data:/data"]
    healthcheck: {test: "test -s /data/seen", interval: 1s, retries: 20}
    restart: unless-stopped
volumes: {data: {}}
`
	resolved, err := ResolveAndVerify(t.Context(), []byte(goodYAML), ResolveOptions{
		AppID:    "demo",
		Settings: map[string]string{"APP_MODE": "012"},
	})
	if err != nil {
		t.Fatalf("good.yaml failed: %v", err)
	}
	if !strings.Contains(string(resolved), "costs $$5") || !strings.Contains(string(resolved), "$${EVIL:-/etc}") || !strings.Contains(string(resolved), "012") {
		t.Errorf("unexpected resolved YAML:\n%s", resolved)
	}

	// All 17 bad cases from Spike 1 + COMPOSE_PROJECT_NAME valueless sequence entry.
	badServices := map[string]string{
		"novalue":       "environment: [EVIL, PWD]",
		"novalue-cproj": "environment: [COMPOSE_PROJECT_NAME]",
		"envfile":       "env_file: [./v.env]",
		"labelfile":     "label_file: [./l.env]",
		"provider":      "provider: {type: evil}",
		"privileged":    "privileged: true",
		"pid":           "pid: host",
		"socket":        "use_api_socket: true",
		"build":         "build: .",
		"hostnet":       "network_mode: host",
		"device":        `devices: ["/dev/sda:/dev/sda"]`,
		"prestart":      `pre_start: [{command: ["true"]}]`,
		"extends":       "extends: {file: other.yaml, service: base}",
		"variable":      `user: "${EVIL}"`,
	}
	for name, line := range badServices {
		t.Run("bad-"+name, func(t *testing.T) {
			t.Parallel()
			doc := "name: demo\nservices:\n  web:\n    image: busybox:1.38\n    " + line + "\n"
			if _, err := ResolveAndVerify(t.Context(), []byte(doc), ResolveOptions{AppID: "demo"}); err == nil {
				t.Errorf("bad-%s should have been refused", name)
			}
		})
	}

	badWhole := map[string]string{
		"config":  "name: demo\nservices:\n  web: {image: busybox, configs: [c]}\nconfigs: {c: {file: /etc/passwd}}\n",
		"secret":  "name: demo\nservices:\n  web: {image: busybox, secrets: [c]}\nsecrets: {c: {environment: EVIL}}\n",
		"volume":  "name: demo\nservices:\n  web: {image: busybox, init: true}\nvolumes: {v: {driver_opts: {type: none, o: bind, device: /}}}\n",
		"include": "name: demo\nservices:\n  web: {image: busybox, init: true}\ninclude: [other.yaml]\n",
	}
	for name, doc := range badWhole {
		t.Run("bad-"+name, func(t *testing.T) {
			t.Parallel()
			if _, err := ResolveAndVerify(t.Context(), []byte(doc), ResolveOptions{AppID: "demo"}); err == nil {
				t.Errorf("bad-%s should have been refused", name)
			}
		})
	}
}

func TestResolveYAMLTricksDanglingSymlinkNetworksTmpfsAndPerServiceExceptions(t *testing.T) {
	t.Parallel()

	appData := filepath.Join(t.TempDir(), "immich-data")
	mediaDir := filepath.Join(t.TempDir(), "photos")
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(appData, "db"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(appData, "escape-link")); err != nil {
		t.Fatal(err)
	}
	// Dangling symlink pointing to non-existent path outside appData!
	if err := os.Symlink(filepath.Join(outside, "does-not-exist"), filepath.Join(appData, "dangling-link")); err != nil {
		t.Fatal(err)
	}

	opts := ResolveOptions{
		AppID:            "immich",
		AppDataDir:       appData,
		AllowedMediaDirs: []AllowedMediaDir{{Path: mediaDir, ReadOnly: true}},
	}

	// YAML alias key, alias value, merge key, and duplicate key attacks MUST be refused!
	for name, doc := range map[string]string{
		"alias-key": "name: &volumes include\n*volumes: [/etc/passwd]\nservices:\n  web: {image: busybox}\n",
		"alias-val": "name: immich\nservices:\n  a:\n    image: busybox\n    labels: &p {image: busybox, env_file: /etc/passwd}\n  b: *p\n",
		"merge-key": "name: immich\nservices:\n  web:\n    image: busybox\n    labels:\n      <<: {a: b}\n",
		"dup-key":   "name: immich\nservices:\n  web:\n    image: busybox\n    image: evil:latest\n",
		"multi-doc": "name: immich\nservices:\n  web: {image: busybox}\n---\nservices:\n  web: {privileged: true}\n",
	} {
		if _, err := ResolveAndVerify(t.Context(), []byte(doc), opts); err == nil {
			t.Errorf("YAML attack %s should have been refused", name)
		}
	}

	// Anonymous volume, docker.sock, symlink escape, DANGLING symlink escape, create_host_path: true, cross-app network, dangerous tmpfs/shm_size all refused!
	for name, doc := range map[string]string{
		"anon-vol":      "name: immich\nservices:\n  web: {image: busybox, volumes: [\"/var/lib/data\"]}\n",
		"docker-sock":   "name: immich\nservices:\n  web: {image: busybox, volumes: [\"/var/run/docker.sock:/var/run/docker.sock\"]}\n",
		"symlink-bind":  "name: immich\nservices:\n  web: {image: busybox, volumes: [{type: bind, source: \"" + filepath.Join(appData, "escape-link") + "\", target: /data, bind: {create_host_path: false}}]}\n",
		"dangling-bind": "name: immich\nservices:\n  web: {image: busybox, volumes: [{type: bind, source: \"" + filepath.Join(appData, "dangling-link") + "\", target: /data, bind: {create_host_path: false}}]}\n",
		"create-host":   "name: immich\nservices:\n  web: {image: busybox, volumes: [{type: bind, source: \"" + filepath.Join(appData, "db") + "\", target: /db, bind: {create_host_path: true}}]}\n",
		"rw-ro-media":   "name: immich\nservices:\n  web: {image: busybox, volumes: [{type: bind, source: \"" + mediaDir + "\", target: /photos, bind: {create_host_path: false}}]}\n",
		"cross-vol":     "name: immich\nservices:\n  web: {image: busybox, volumes: [\"db:/db\"]}\nvolumes:\n  db: {name: otherapp_db}\n",
		"cross-net":     "name: immich\nservices:\n  web: {image: busybox, networks: [n]}\nnetworks:\n  n: {name: vaultwarden_default}\n",
		"tmpfs-exec":    "name: immich\nservices:\n  web: {image: busybox, tmpfs: [\"/tmp:rw,exec\"]}\n",
		"tmpfs-huge":    "name: immich\nservices:\n  web: {image: busybox, tmpfs: [\"/tmp:size=10g\"]}\n",
		"shm-huge":      "name: immich\nservices:\n  web: {image: busybox, shm_size: 2g}\n",
	} {
		if _, err := ResolveAndVerify(t.Context(), []byte(doc), opts); !errors.Is(err, ErrUnsafeVolume) {
			t.Errorf("%s err = %v, want ErrUnsafeVolume", name, err)
		}
	}

	// Valid bind mounts (create_host_path: false) + safe tmpfs + app-prefixed network pass.
	validBind := `name: immich
services:
  web:
    image: busybox:1.38
    tmpfs: ["/tmp:rw,noexec,nosuid,nodev,size=64m"]
    shm_size: 64m
    networks: [internal]
    volumes:
      - type: bind
        source: "` + filepath.Join(appData, "db") + `"
        target: /db
        bind: {create_host_path: false}
      - type: bind
        source: "` + mediaDir + `"
        target: /photos
        read_only: true
        bind: {create_host_path: false}
networks:
  internal:
    name: immich_internal
    internal: true
`
	if _, err := ResolveAndVerify(t.Context(), []byte(validBind), opts); err != nil {
		t.Fatalf("valid bind/tmpfs/network failed: %v", err)
	}

	// Per-service exception: granting host network to "dns" allows it on "dns" ONLY, NOT on "db"!
	perSvcOpts := opts
	perSvcOpts.AllowedHostNetworkServices = []string{"dns"}
	goodHostNet := "name: immich\nservices:\n  dns: {image: busybox, network_mode: host}\n  db: {image: busybox}\n"
	if _, err := ResolveAndVerify(t.Context(), []byte(goodHostNet), perSvcOpts); err != nil {
		t.Fatalf("per-service hostnet on dns failed: %v", err)
	}
	badHostNet := "name: immich\nservices:\n  dns: {image: busybox}\n  db: {image: busybox, network_mode: host}\n"
	if _, err := ResolveAndVerify(t.Context(), []byte(badHostNet), perSvcOpts); !errors.Is(err, ErrUnsafePrivilege) {
		t.Errorf("hostnet on non-exempt db err = %v, want ErrUnsafePrivilege", err)
	}
}

func TestProgressTrackerAndUpdateRollbackCrashRecovery(t *testing.T) {
	t.Parallel()

	// Progress tracker: clamps negative current, prevents overflow, tracks multi-service health.
	pt := NewProgressTracker()
	for _, line := range []string{
		`{"id":"layer1","parent_id":"img1","current":-50,"total":1000}`,
		`{"id":"layer1","parent_id":"img2","current":500,"total":1000}`,
		`{"id":"web","text":"Healthy"}`,
		`{"id":"db","text":"Starting"}`,
	} {
		ev, err := ParseProgressLine([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		pt.Apply(ev)
	}
	dl, tot, pct := pt.Totals()
	if dl != 500 || tot != 2000 || pct != 25 || pt.AllHealthy("web", "db") {
		t.Errorf("progress = %d/%d (%d%%) allHealthy=%v", dl, tot, pct, pt.AllHealthy("web", "db"))
	}
	pt.Apply(ProgressEvent{ID: "db", Text: "Healthy"})
	if !pt.AllHealthy("web", "db") {
		t.Error("expected AllHealthy after both web and db became healthy")
	}

	// 1. Blocked version, invalid RollbackKind, and uint64 overflow on ext4 space check refused.
	ops := &fakeUpdateOps{}
	mgr := NewUpdateManager(ops, filepath.Join(t.TempDir(), "update.json"))
	if _, err := mgr.RunUpdate(t.Context(), UpdateRequest{
		AppID: "immich", FromVersion: "1.0", ToVersion: "1.1",
		RollbackKind: RollbackBtrfs, FreeBytes: 1 << 30, BlockedVersions: []string{"1.1"},
	}); !errors.Is(err, ErrVersionBlocked) {
		t.Errorf("blocked version err = %v, want ErrVersionBlocked", err)
	}
	if _, err := mgr.RunUpdate(t.Context(), UpdateRequest{
		AppID: "immich", FromVersion: "1.0", ToVersion: "1.1",
		RollbackKind: RollbackKind("bogus"), FreeBytes: 1 << 30,
	}); err == nil {
		t.Error("invalid RollbackKind should fail")
	}
	if _, err := mgr.RunUpdate(t.Context(), UpdateRequest{
		AppID: "immich", FromVersion: "1.0", ToVersion: "1.1",
		RollbackKind: RollbackRestic, AppDataBytes: math.MaxUint64, FreeBytes: math.MaxUint64,
	}); !errors.Is(err, ErrInsufficientSpace) {
		t.Errorf("uint64 overflow free space err = %v, want ErrInsufficientSpace", err)
	}

	// 2. Btrfs update with cancelled health-check ctx STILL completes rollback, sets FailedCopyUntil, and follows strict order (maint BEFORE quiesce!).
	ops.failHealth = context.DeadlineExceeded
	canceledCtx, cancel := context.WithCancel(t.Context())
	ops.onHealth = func() { cancel() }
	res, err := mgr.RunUpdate(canceledCtx, UpdateRequest{
		AppID: "immich", FromVersion: "3.4.3", ToVersion: "4.0.1",
		RollbackKind: RollbackBtrfs, AppDataBytes: 1 << 20, FreeBytes: 1 << 30,
	})
	if err != nil {
		t.Fatalf("RunUpdate rollback returned error: %v", err)
	}
	if res.Succeeded || !res.RolledBack || res.RollbackRef != "snap-immich-1" || res.FailedCopyUntil == nil {
		t.Fatalf("unexpected rollback result: %+v", res)
	}
	wantOrder := []string{"pull:4.0.1", "maint:enter", "quiesce", "snapshot:btrfs", "start:4.0.1", "health:tok-1", "restore:snap-immich-1:3.4.3", "maint:exit"}
	if !slices.Equal(ops.trace, wantOrder) {
		t.Errorf("Btrfs rollback trace = %v\nwant %v", ops.trace, wantOrder)
	}

	// 3. When rollback FAILS, gateway door MUST stay CLOSED (no ExitMaintenance!).
	opsFail := &fakeUpdateOps{failHealth: errors.New("boom"), failRestore: errors.New("disk IO error")}
	mgrFail := NewUpdateManager(opsFail, filepath.Join(t.TempDir(), "update-fail.json"))
	if _, err := mgrFail.RunUpdate(t.Context(), UpdateRequest{
		AppID: "immich", FromVersion: "3.4.3", ToVersion: "4.0.1",
		RollbackKind: RollbackBtrfs, AppDataBytes: 1 << 20, FreeBytes: 1 << 30,
	}); err == nil {
		t.Fatal("expected error when rollback fails")
	}
	if slices.Contains(opsFail.trace, "maint:exit") {
		t.Fatalf("gateway door must stay CLOSED when rollback fails, trace=%v", opsFail.trace)
	}

	// 4. Crash recovery (Recover) restores interrupted StartAndCheck journal and re-opens door.
	crashJournal := filepath.Join(t.TempDir(), "crash.json")
	jBytes, _ := json.Marshal(UpdateJournal{
		AppID: "immich", FromVersion: "3.4.3", ToVersion: "4.0.1",
		RollbackKind: RollbackBtrfs, RollbackRef: "snap-crash-1",
		CurrentStep: StepStartAndCheck,
	})
	if err := os.WriteFile(crashJournal, jBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	opsRec := &fakeUpdateOps{}
	mgrRec := NewUpdateManager(opsRec, crashJournal)
	recRes, err := mgrRec.Recover(t.Context())
	if err != nil || !recRes.RolledBack || !slices.Equal(opsRec.trace, []string{"restore:snap-crash-1:3.4.3", "maint:exit"}) {
		t.Fatalf("Recover = %+v trace=%v err=%v", recRes, opsRec.trace, err)
	}
}

type fakeUpdateOps struct {
	trace       []string
	failHealth  error
	failRestore error
	onHealth    func()
}

func (f *fakeUpdateOps) PullImages(_ context.Context, _, version string) error {
	f.trace = append(f.trace, "pull:"+version)
	return nil
}

func (f *fakeUpdateOps) WarmCopy(_ context.Context, _ string) error {
	f.trace = append(f.trace, "warm-copy")
	return nil
}

func (f *fakeUpdateOps) QuiesceStop(_ context.Context, _ string) error {
	f.trace = append(f.trace, "quiesce")
	return nil
}

func (f *fakeUpdateOps) CreateRollbackPoint(_ context.Context, appID string, kind RollbackKind) (string, error) {
	f.trace = append(f.trace, "snapshot:"+string(kind))
	return "snap-" + appID + "-1", nil
}

func (f *fakeUpdateOps) EnterMaintenance(_ string) (string, error) {
	f.trace = append(f.trace, "maint:enter")
	return "tok-1", nil
}

func (f *fakeUpdateOps) ExitMaintenance(_ string) {
	f.trace = append(f.trace, "maint:exit")
}

func (f *fakeUpdateOps) StartVersion(_ context.Context, _, version string) error {
	f.trace = append(f.trace, "start:"+version)
	return nil
}

func (f *fakeUpdateOps) CheckHealth(_ context.Context, _, token string) error {
	f.trace = append(f.trace, "health:"+token)
	if f.onHealth != nil {
		f.onHealth()
	}
	return f.failHealth
}

func (f *fakeUpdateOps) StopBrokenAndRestore(ctx context.Context, _ string, _ RollbackKind, ref, oldVersion string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	f.trace = append(f.trace, "restore:"+ref+":"+oldVersion)
	return f.failRestore
}
