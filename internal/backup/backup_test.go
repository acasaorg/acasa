package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestRecoveryKeyTargetsSSRFInjectionAndResticParsers(t *testing.T) {
	t.Parallel()

	key := GenerateRecoveryKey()
	if err := ValidateRecoveryKey(key); err != nil {
		t.Fatalf("generated key invalid: %v", err)
	}
	if err := ValidateRecoveryKey("too-short"); !errors.Is(err, ErrInvalidRecoveryKey) {
		t.Fatalf("bad key err = %v, want ErrInvalidRecoveryKey", err)
	}
	fp := KeyFingerprint(key)
	if len(fp) != 16 || strings.Contains(key, fp) {
		t.Errorf("unexpected fingerprint %q", fp)
	}

	// Local target rejects "/", relative paths, and OS directories like /etc.
	for _, badPath := range []string{"/", "relative/repo", "/etc/acasa", "/var/lib/acasa/../etc"} {
		if _, _, err := (TargetConfig{Kind: TargetLocal, LocalPath: badPath}).RepositorySpec(key); !errors.Is(err, ErrInvalidTarget) {
			t.Errorf("expected local path %q to be rejected", badPath)
		}
	}

	// SFTP / Acasa rejects leading '-' SSH option injection, shell metachars, and traversal.
	for _, bad := range []TargetConfig{
		{Kind: TargetSFTP, SFTPUser: "-oProxyCommand=id", SFTPHost: "backup.example.com", SFTPPath: "/repo"},
		{Kind: TargetSFTP, SFTPUser: "acasa", SFTPHost: "-F.cfg", SFTPPath: "/repo"},
		{Kind: TargetSFTP, SFTPUser: "acasa", SFTPHost: "backup.example.com", SFTPPath: "-repo"},
		{Kind: TargetSFTP, SFTPUser: "acasa", SFTPHost: "backup.example.com", SFTPPath: "/repo;id"},
		{Kind: TargetSFTP, SFTPUser: "acasa", SFTPHost: "backup.example.com", SFTPPath: "/repo/../etc"},
		{Kind: TargetSFTP, SFTPUser: "acasa", SFTPHost: "127.0.0.1", SFTPPath: "/repo"},
	} {
		if _, _, err := bad.RepositorySpec(key); !errors.Is(err, ErrInvalidTarget) {
			t.Errorf("expected SFTP config %+v to be rejected", bad)
		}
	}
	if repo, env, err := (TargetConfig{
		Kind: TargetAcasa, SFTPUser: "acasa_bkp", SFTPHost: "friend.example.com", SFTPPath: "/srv/backups/home",
	}).RepositorySpec(key); err != nil || !strings.HasPrefix(repo, "sftp:acasa_bkp@friend.example.com:") || len(env.Vars()) != 1 {
		t.Fatalf("valid TargetAcasa failed: %q err=%v", repo, err)
	}

	// S3 SSRF, plaintext HTTP, empty host, non-canonical IPv4, missing bucket, query/fragment all blocked!
	for _, badURL := range []string{
		"http://s3.example.com/bucket",
		"https://:9000/bucket",
		"https://169.254.169.254/bucket",
		"https://127.0.0.1/bucket",
		"https://sub.localhost/bucket",
		"https://0.0.0.1/bucket",
		"https://100.100.100.200/bucket",
		"https://255.255.255.255/bucket",
		"https://[64:ff9b::169.254.169.254]/bucket",
		"https://[::ffff:127.0.0.1]/bucket",
		"https://[fe80::1%25eth0]/bucket",
		"https://2130706433/bucket",
		"https://0177.0.0.1/bucket",
		"https://192.168.1.20:9000/bucket",
		"https://s3.example.com/",
		"https://s3.example.com/bucket?x=1",
		"https://s3.example.com/bucket#frag",
		"https://s3.example.com/bucket/../other",
	} {
		if _, _, err := (TargetConfig{
			Kind: TargetS3, S3Endpoint: badURL, AWSAccessKeyID: "k", AWSSecretKey: "s",
		}).RepositorySpec(key); !errors.Is(err, ErrInvalidTarget) {
			t.Errorf("expected S3 endpoint %q to be rejected", badURL)
		}
	}

	// Explicit AllowPrivate allows HTTPS LAN S3; AllowPrivate+AllowInsecureHTTP allows LAN HTTP MinIO.
	cfgLAN := TargetConfig{
		Kind: TargetS3, S3Endpoint: "https://192.168.1.20:9000/bucket",
		AWSAccessKeyID: "ak-secret-1", AWSSecretKey: "sk-secret-2", AllowPrivate: true,
	}
	repo, env, err := cfgLAN.RepositorySpec(key)
	if err != nil || !strings.HasPrefix(repo, "s3:https://") || len(env.Vars()) != 3 {
		t.Fatalf("valid LAN S3 spec = %q env=%d err=%v", repo, len(env.Vars()), err)
	}
	// Redaction check: String() and GoString() MUST NOT leak AWS keys or recovery key!
	if strings.Contains(cfgLAN.String(), "sk-secret-2") || strings.Contains(env.String(), key) || strings.Contains(env.GoString(), "sk-secret-2") {
		t.Error("secret leaked via String/GoString")
	}

	// Parse restic JSON outputs (backup, snapshots, check, restore).
	backupOut := "{\"message_type\":\"status\",\"percent_done\":0.5}\n{\"message_type\":\"summary\",\"files_new\":12,\"data_added\":4096,\"snapshot_id\":\"abcdef0123456789\"}\n"
	sum, err := ParseBackupSummary([]byte(backupOut))
	if err != nil || sum.FilesNew != 12 || sum.SnapshotID != "abcdef0123456789" {
		t.Fatalf("ParseBackupSummary = %+v, %v", sum, err)
	}
	snaps, err := ParseSnapshots([]byte(`[{"id":"11111111aaaaaaaa","short_id":"11111111","time":"2026-12-23T10:00:00Z"},{"id":"22222222bbbbbbbb","short_id":"22222222","time":"2026-12-24T10:00:00Z"}]`))
	if err != nil || len(snaps) != 2 || snaps[0].ShortID != "22222222" {
		t.Fatalf("ParseSnapshots = %+v, %v", snaps, err)
	}
	chk, err := ParseCheckSummary([]byte(`{"message_type":"summary","num_errors":0,"broken_packs":0}`))
	if err != nil || chk.NumErrors != 0 {
		t.Fatalf("ParseCheckSummary = %+v, %v", chk, err)
	}
	restSum, err := ParseRestoreSummary([]byte(`{"message_type":"summary","total_files":5,"files_restored":5,"bytes_restored":2048}`))
	if err != nil || restSum.FilesRestored != 5 {
		t.Fatalf("ParseRestoreSummary = %+v, %v", restSum, err)
	}
}

func TestManagerConfirmationKeyRotationConcurrencyAndTestRestore(t *testing.T) {
	t.Parallel()

	key := GenerateRecoveryKey()
	statusPath := filepath.Join(t.TempDir(), "backup-status.json")
	repoPath := filepath.Join(t.TempDir(), "restic-repo")
	stagingBase := filepath.Join(t.TempDir(), "restore-staging")

	var (
		alertMu sync.Mutex
		alerts  []string
		mgr     *Manager
	)
	runner := &fakeResticRunner{secretToEchoOnErr: key}
	var err error
	mgr, err = NewManager(runner, TargetConfig{Kind: TargetLocal, LocalPath: repoPath}, key, statusPath, func(code, detail string) {
		// Verify calling mgr.Status() inside onAlert NEVER deadlocks!
		_ = mgr.Status()
		alertMu.Lock()
		alerts = append(alerts, code+":"+detail)
		alertMu.Unlock()
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := mgr.SetRestoreStagingDir(stagingBase); err != nil {
		t.Fatal(err)
	}

	// 1. Backup MUST refuse until user confirms saving the recovery key.
	if _, err := mgr.RunBackup(t.Context(), []string{"/var/lib/acasa/db"}, []string{"acasa"}); !errors.Is(err, ErrRecoveryKeyNotConfirmed) {
		t.Fatalf("unconfirmed backup err = %v, want ErrRecoveryKeyNotConfirmed", err)
	}
	if err := mgr.ConfirmRecoveryKey(GenerateRecoveryKey()); !errors.Is(err, ErrInvalidRecoveryKey) {
		t.Fatalf("wrong key confirmation err = %v, want ErrInvalidRecoveryKey", err)
	}
	if err := mgr.ConfirmRecoveryKey(key); err != nil {
		t.Fatalf("ConfirmRecoveryKey: %v", err)
	}

	// Invalid tags and paths fail closed.
	if _, err := mgr.RunBackup(t.Context(), []string{"/var/lib/acasa/db"}, []string{"-badtag"}); err == nil {
		t.Error("expected leading-dash tag to fail")
	}
	if _, err := mgr.RunBackup(t.Context(), []string{"/"}, []string{"daily"}); err == nil {
		t.Error("expected root path / to fail")
	}

	// 2. Backup runs with recovery key ONLY in Env, never CLI args, NOT yet VerifiedWorking!
	sum, err := mgr.RunBackup(t.Context(), []string{"/var/lib/acasa/db", "/srv/acasa/apps/immich"}, []string{"daily"})
	if err != nil || sum.SnapshotID == "" {
		t.Fatalf("RunBackup = %+v, %v", sum, err)
	}
	for _, arg := range runner.lastCmd.Args {
		if strings.Contains(arg, key) {
			t.Fatal("recovery key leaked into CLI arguments!")
		}
	}
	if !slices.Contains(runner.lastCmd.Env.Vars(), "RESTIC_PASSWORD="+key) {
		t.Error("expected RESTIC_PASSWORD in command Env")
	}
	if mgr.Status().VerifiedWorking {
		t.Error("backup must NOT be marked VerifiedWorking before a test restore passes")
	}

	// 3. Monthly test restore uses stagingBase, passes --include, checks readable file, and cleans up read-only dirs!
	restSum, err := mgr.RunTestRestore(t.Context(), "", nil)
	if err != nil || restSum.FilesRestored == 0 {
		t.Fatalf("RunTestRestore = %+v, %v", restSum, err)
	}
	if !mgr.Status().VerifiedWorking || !mgr.Status().LastTestRestoreOK {
		t.Errorf("expected VerifiedWorking after test restore: %+v", mgr.Status())
	}
	if entries, _ := os.ReadDir(stagingBase); len(entries) != 0 {
		t.Errorf("staging dir was not cleaned up (read-only subdir leaked): %v", entries)
	}

	// 4. Key rotation resets RecoveryKeyConfirmed and VerifiedWorking on reload!
	newKey := GenerateRecoveryKey()
	mgrRotated, err := NewManager(runner, TargetConfig{Kind: TargetLocal, LocalPath: repoPath}, newKey, statusPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	if mgrRotated.Status().RecoveryKeyConfirmed || mgrRotated.Status().VerifiedWorking {
		t.Errorf("rotated key must reset confirmation and verification: %+v", mgrRotated.Status())
	}

	// 5. Partial restore (FilesRestored < TotalFiles) fails verification and fires alert.
	runner.partialRestore = true
	if _, err := mgr.RunTestRestore(t.Context(), "/srv/acasa/apps/immich", nil); !errors.Is(err, ErrTestRestoreFailed) {
		t.Fatalf("partial restore err = %v, want ErrTestRestoreFailed", err)
	}
	runner.partialRestore = false

	// 6. Failing restore scrubs recovery key from returned error and fires alert without deadlock.
	runner.failRestore = true
	_, ferr := mgr.RunTestRestore(t.Context(), "", nil)
	if !errors.Is(ferr, ErrTestRestoreFailed) || strings.Contains(ferr.Error(), key) {
		t.Fatalf("failing test restore err = %v (must not contain recovery key)", ferr)
	}
	alertMu.Lock()
	alertCount := len(alerts)
	alertMu.Unlock()
	if mgr.Status().VerifiedWorking || alertCount < 2 {
		t.Errorf("expected failure status & alerts, status=%+v alerts=%d", mgr.Status(), alertCount)
	}
}

type fakeResticRunner struct {
	mu                sync.Mutex
	lastCmd           Command
	failRestore       bool
	partialRestore    bool
	secretToEchoOnErr string
}

func (f *fakeResticRunner) Run(_ context.Context, cmd Command) ([]byte, error) {
	f.mu.Lock()
	f.lastCmd = cmd
	failRestore := f.failRestore
	partialRestore := f.partialRestore
	secretEcho := f.secretToEchoOnErr
	f.mu.Unlock()

	switch {
	case slices.Contains(cmd.Args, "backup"):
		return []byte(`{"message_type":"summary","files_new":8,"data_added":1024,"snapshot_id":"deadbeef12345678"}`), nil
	case slices.Contains(cmd.Args, "snapshots"):
		return []byte(`[{"id":"deadbeef12345678","short_id":"deadbeef","time":"2026-12-24T12:00:00Z","paths":["/var/lib/acasa/db","/srv/acasa/apps/immich"]}]`), nil
	case slices.Contains(cmd.Args, "restore"):
		if failRestore {
			return nil, errors.New("corrupt pack while using password " + secretEcho)
		}
		// Write a real file inside a 0500 read-only subdir under --target to exercise verification + cleanup!
		if idx := slices.Index(cmd.Args, "--target"); idx >= 0 && idx+1 < len(cmd.Args) {
			roDir := filepath.Join(cmd.Args[idx+1], "ro-app")
			_ = os.MkdirAll(roDir, 0o700)
			_ = os.WriteFile(filepath.Join(roDir, "db.sqlite"), []byte("ok"), 0o400)
			_ = os.Chmod(roDir, 0o500)
		}
		if partialRestore {
			return []byte(`{"message_type":"summary","total_files":8,"files_restored":3,"total_bytes":1024,"bytes_restored":400}`), nil
		}
		return []byte(`{"message_type":"summary","total_files":8,"files_restored":8,"total_bytes":1024,"bytes_restored":1024}`), nil
	default:
		return nil, errors.New("unexpected restic subcommand")
	}
}
