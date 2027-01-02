package hostd

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"

	"github.com/acasaorg/acasa/internal/apps"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

const (
	kuma      = "uptime-kuma"
	kumaImage = "docker.io/louislam/uptime-kuma:2.5.13@sha256:d4cc60d8f4f2b103425ae4206ddbb2f2cc8f01b3280c7b9f9b4f1a5dc9eb279e"
)

func approve(t *testing.T, srv *Server, account, password string) error {
	t.Helper()
	return carryOut(t, srv, &hostdv1.MakePlanRequest{Action: &hostdv1.MakePlanRequest_DeleteApp{DeleteApp: &hostdv1.DeleteApp{AppId: kuma}}}, account, password)
}

func carryOut(t *testing.T, srv *Server, plan *hostdv1.MakePlanRequest, account, password string) error {
	t.Helper()
	p, err := srv.MakePlan(t.Context(), plan)
	if err != nil {
		return err
	}
	_, err = srv.ConfirmPlan(t.Context(), &hostdv1.ConfirmPlanRequest{
		PlanId: p.GetPlanId(), Proof: &hostdv1.ConfirmPlanRequest_Password{Password: &hostdv1.PasswordProof{AccountId: account, Password: password}},
	})
	return err
}

func approveDeletion(t *testing.T, srv *Server) {
	t.Helper()
	if err := approve(t, srv, ana, anaPassword); err != nil {
		t.Fatal(err)
	}
}

func TestDataGoesOnlyWithAPassword(t *testing.T) {
	srv, rt, appsDir, now := setupAppServer(t)
	install := func() {
		t.Helper()
		if _, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 1, "2.5.13", "", *now)); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(why string) {
		t.Helper()
		rt.mu.Lock()
		rt.calls = nil
		rt.mu.Unlock()
		_, err := srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: kuma, DeleteData: true})
		if c, r := errorReason(err); c != codes.PermissionDenied || r != "NOT_APPROVED" {
			t.Errorf("%s: got %v", why, err)
		}
		if _, err := os.Stat(filepath.Join(appsDir, kuma, "data")); err != nil || len(rt.calls) > 0 {
			t.Errorf("%s: %v, and it called %v", why, err, rt.calls)
		}
	}
	if err := approve(t, srv, ana, anaPassword); err == nil {
		t.Error("an app that isn't here can be deleted")
	}
	install()
	refused("without a plan")
	if err := approve(t, srv, ana, "wrong wrong wrong"); err == nil {
		t.Error("a wrong password is right")
	}
	refused("with a wrong password")
	approveDeletion(t, srv)
	*now = now.Add(deletionLifetime)
	refused("too late")
	approveDeletion(t, srv)
	install()
	refused("after it was installed again")
	approveDeletion(t, srv)
	if _, err := srv.StartApp(t.Context(), &hostdv1.StartAppRequest{AppId: kuma}); err != nil {
		t.Fatal(err)
	}
	refused("after it was started again")
	if err := carryOut(t, srv, addAdmin(eve, evePassword), ana, anaPassword); err != nil {
		t.Fatal(err)
	}
	if err := approve(t, srv, eve, evePassword); err != nil {
		t.Fatal(err)
	}
	if err := carryOut(t, srv, removeAdmin(eve), ana, anaPassword); err != nil {
		t.Fatal(err)
	}
	refused("by somebody who is no admin any more")

	// The containers don't go at first. The same approval is enough for the next try.
	approveDeletion(t, srv)
	rt.mu.Lock()
	rt.downErr = os.ErrDeadlineExceeded
	rt.mu.Unlock()
	remove := func() error {
		_, err := srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: kuma, DeleteData: true})
		return err
	}
	if _, r := errorReason(remove()); r != "CONTAINER_REMOVE_FAILED" {
		t.Errorf("got %s", r)
	}
	rt.mu.Lock()
	rt.downErr = nil
	rt.mu.Unlock()
	if err := remove(); err != nil {
		t.Fatal(err)
	}
	left, err := os.ReadDir(appsDir)
	if err != nil || len(left) > 0 {
		t.Errorf("left: %v, %v", left, err)
	}
	if !slices.Equal(rt.images, []string{kumaImage}) {
		t.Errorf("deleted the images %v", rt.images)
	}
	if st, err := srv.loadHostAppsLocked(); err != nil || len(st.Apps) > 0 {
		t.Errorf("left: %v, %v", st, err)
	}
	install()
	refused("a second time")
}

func TestAnotherAppKeepsItsImage(t *testing.T) {
	srv, rt, appsDir, now := setupAppServer(t)
	if _, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 1, "2.5.13", "", *now)); err != nil {
		t.Fatal(err)
	}
	// It is uninstalled, so no container uses the image.
	if err := os.CopyFS(filepath.Join(appsDir, "other"), os.DirFS(filepath.Join(appsDir, kuma))); err != nil {
		t.Fatal(err)
	}
	// Another name can mean the same image.
	file := filepath.Join(appsDir, "other", appMetaDirName, appResolvedName)
	raw, err := os.ReadFile(file) //nolint:gosec // in the folder of the test
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, bytes.ReplaceAll(raw, []byte("uptime-kuma:2.5.13@"), []byte("uptime-kuma:2@")), 0o600); err != nil {
		t.Fatal(err)
	}
	approveDeletion(t, srv)
	if _, err := srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: kuma, DeleteData: true}); err != nil {
		t.Fatal(err)
	}
	if len(rt.images) > 0 {
		t.Errorf("deleted the images %v", rt.images)
	}
}

// Docker stops between the containers and the images. The data goes at once, and
// the images as soon as Docker is there.
func TestTheImagesWaitForDocker(t *testing.T) {
	srv, rt, appsDir, now := setupAppServer(t)
	if _, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 1, "2.5.13", "", *now)); err != nil {
		t.Fatal(err)
	}
	approveDeletion(t, srv)
	rt.mu.Lock()
	rt.imageErr = apps.ErrDockerUnavailable
	rt.mu.Unlock()
	if _, err := srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: kuma, DeleteData: true}); err != nil {
		t.Fatal(err)
	}
	var files []string
	if err := filepath.WalkDir(appsDir, func(path string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			files = append(files, filepath.Base(path))
		}
		return err
	}); err != nil || !slices.Equal(files, []string{appResolvedName}) {
		t.Errorf("left: %v, %v", files, err)
	}
	if list, err := srv.ListApps(t.Context(), &hostdv1.ListAppsRequest{}); err != nil || len(list.GetApps()) > 0 {
		t.Errorf("still here: %v, %v", list, err)
	}
	rt.mu.Lock()
	rt.imageErr, rt.images = nil, nil
	rt.mu.Unlock()
	srv.sweepApps(t.Context())
	if left, err := os.ReadDir(appsDir); err != nil || len(left) > 0 || !slices.Equal(rt.images, []string{kumaImage}) {
		t.Errorf("left: %v, %v, deleted the images %v", left, err, rt.images)
	}
}

// The power goes right after the folder got its new name.
func TestTheNextStartFinishesADeletion(t *testing.T) {
	srv, rt, appsDir, now := setupAppServer(t)
	if _, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 1, "2.5.13", "", *now)); err != nil {
		t.Fatal(err)
	}
	if err := setAppAside(appsDir, kuma); err != nil {
		t.Fatal(err)
	}
	// Nothing of an app with a longer name belongs to it.
	longer := filepath.Join(appsDir, appRemovePrefix+kuma+"-two-abc")
	if err := os.Mkdir(longer, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := srv.sweepApp(t.Context(), srv.appCfg, kuma); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(longer); err != nil {
		t.Error(err)
	}
	srv.sweepApps(t.Context())
	left, err := os.ReadDir(appsDir)
	if err != nil || len(left) > 0 || !slices.Equal(rt.images, []string{kumaImage}) {
		t.Errorf("left: %v, %v, deleted the images %v", left, err, rt.images)
	}
	if st, err := srv.loadHostAppsLocked(); err != nil || len(st.Apps) > 0 {
		t.Errorf("left: %v, %v", st, err)
	}
}

func TestPlanDeletionIgnoresWorkingDirWhenAppsDirEmpty(t *testing.T) {
	srv, _, _, _ := setupAppServer(t)
	srv.mu.Lock()
	srv.appCfg.AppsDir = ""
	srv.mu.Unlock()
	wd := t.TempDir()
	if err := os.Mkdir(filepath.Join(wd, kuma), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(wd)
	err := approve(t, srv, ana, anaPassword)
	if c, r := errorReason(err); c != codes.NotFound || r != "APP_NOT_INSTALLED" {
		t.Fatalf("expected APP_NOT_INSTALLED without checking CWD, got %v", err)
	}
}

func TestResetAdminsRevokesDeletionAndDamagedAppDeletesCleanly(t *testing.T) {
	srv, _, appsDir, now := setupAppServer(t)
	if _, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, srv, 1, "2.5.13", "", *now)); err != nil {
		t.Fatal(err)
	}

	// ResetAdmins must revoke any pending DeleteApp approval.
	approveDeletion(t, srv)
	rootCtx := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: socketUser{uid: uint32(os.Geteuid())}}) //nolint:gosec // test process uid fits uint32
	resetRes, err := srv.ResetAdmins(rootCtx, &hostdv1.ResetAdminsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: kuma, DeleteData: true}); err == nil {
		t.Fatal("RemoveApp succeeded after ResetAdmins")
	} else if c, r := errorReason(err); c != codes.FailedPrecondition && (c != codes.PermissionDenied || r != "NOT_APPROVED") {
		t.Fatalf("unexpected error after ResetAdmins: %v", err)
	}
	// Restore admin credential so we can verify deleting a damaged app.
	if _, err := srv.ClaimServer(t.Context(), &hostdv1.ClaimServerRequest{
		SetupCode: resetRes.GetSetupCode(),
		AccountId: ana,
		Password:  anaPassword,
	}); err != nil {
		t.Fatal(err)
	}
	// After ResetAdmins, the previous approval must still be gone.
	if _, err := srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: kuma, DeleteData: true}); err == nil {
		t.Fatal("stale approval survived ResetAdmins + SetFirstAdmin")
	} else if c, r := errorReason(err); c != codes.PermissionDenied || r != "NOT_APPROVED" {
		t.Fatalf("expected NOT_APPROVED after ResetAdmins, got %v", err)
	}

	// Corrupt app metadata (damaged state) and verify password-approved deletion cleans everything up.
	metaPath := filepath.Join(appsDir, kuma, appMetaDirName, appMetaFileName)
	if err := os.WriteFile(metaPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	approveDeletion(t, srv)
	if _, err := srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: kuma, DeleteData: true}); err != nil {
		t.Fatalf("delete damaged app: %v", err)
	}
	if left, err := os.ReadDir(appsDir); err != nil || len(left) > 0 {
		t.Errorf("damaged app left files: %v, %v", left, err)
	}
	if st, err := srv.loadHostAppsLocked(); err != nil || len(st.Apps) > 0 {
		t.Errorf("damaged app left hostd state: %v, %v", st, err)
	}
}
