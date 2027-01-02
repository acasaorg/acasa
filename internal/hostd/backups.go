package hostd

import (
	"context"
	"log/slog"
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/acasaorg/acasa/internal/backup/report"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

// catchUp is how long a server that was off has for the backups that it missed.
// Its timer waits up to half an hour.
const catchUp = 2 * time.Hour

// GetBackupStatus implements the contract.
func (s *Server) GetBackupStatus(context.Context, *hostdv1.GetBackupStatusRequest) (*hostdv1.GetBackupStatusResponse, error) {
	r, err := report.Load(s.dir)
	if err != nil {
		slog.Error("nobody knows how the backups are doing", "error", err)
		return &hostdv1.GetBackupStatusResponse{SetUp: true, Problem: string(report.Other)}, nil
	}
	if r == nil {
		return &hostdv1.GetBackupStatusResponse{}, nil
	}
	out := &hostdv1.GetBackupStatusResponse{
		SetUp: true, Good: int64(r.Good), Problem: string(r.Problem), Late: r.IsLate(s.now()) && s.uptime() > catchUp,
		MissingApps: r.MissingApps,
	}
	if !r.LastGood.IsZero() {
		out.LastGood = timestamppb.New(r.LastGood)
	}
	return out, nil
}

// uptime is how long the server is on, or 0.
func uptime() time.Duration {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		return 0
	}
	return time.Duration(info.Uptime) * time.Second
}
