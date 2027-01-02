package doctor

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/backup/report"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

// checkBackups asks acasa-hostd, because only root may read the report. When it
// doesn't answer, the check "hostd" says why.
func checkBackups(ctx context.Context, cfg Config) Check {
	unknown := func(code, reason string) Check {
		return result("backups", StatusUnknown, code, "acasa-hostd didn't say how the backups are doing", map[string]string{"reason": reason})
	}
	socket, err := filepath.Abs(cfg.HostSocket)
	if err != nil {
		return unknown("unreachable", errReason(err))
	}
	conn, err := grpc.NewClient("unix:"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return unknown("unreachable", errReason(err))
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	got, err := hostdv1.NewHostServiceClient(conn).GetBackupStatus(ctx, &hostdv1.GetBackupStatusRequest{})
	if status.Code(err) == codes.Unimplemented {
		return unknown("version_mismatch", "older_hostd")
	}
	if err != nil {
		return unknown("unreachable", errReason(err))
	}
	if !got.GetSetUp() {
		return result("backups", StatusOK, "not_set_up", "backups aren't set up; use sudo acasa backup setup", nil)
	}
	details := map[string]string{"good": strconv.FormatInt(got.GetGood(), 10)}
	if got.GetProblem() != "" {
		details["problem"] = got.GetProblem()
	}
	switch {
	case got.GetLate():
		return result("backups", StatusFail, "backup_late", "there has been no good backup for two days; use sudo acasa backup status", details)
	case got.GetProblem() == string(report.Apps):
		details["missing_apps"] = strings.Join(got.GetMissingApps(), " ")
		return result("backups", StatusWarn, "backup_without_apps", "the last backup doesn't have every app; use sudo acasa backup status", details)
	case got.GetProblem() != "":
		return result("backups", StatusWarn, "backup_failed", "the last backup didn't work; use sudo acasa backup status", details)
	}
	return result("backups", StatusOK, "ok", "the last backup was read back and is good", details)
}
