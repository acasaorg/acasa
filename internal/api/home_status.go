package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// BackupStatus summarizes the server's verified backup health for the Home screen.
type BackupStatus struct {
	State           string     `json:"state" enum:"not_configured,healthy,warning,failed" doc:"Overall backup status"`
	DestinationKind string     `json:"destination_kind,omitempty" doc:"Where backups go, such as local, sftp or s3"`
	SnapshotCount   int        `json:"snapshot_count" doc:"Number of verified backup snapshots"`
	LastVerifiedAt  *time.Time `json:"last_verified_at,omitempty" doc:"When the last backup passed read-back verification"`
	NextScheduledAt *time.Time `json:"next_scheduled_at,omitempty" doc:"When the next scheduled backup will run"`
}

// RemoteAccessAddress is one reachable address advertised by an active remote access provider.
type RemoteAccessAddress struct {
	Label string `json:"label" doc:"Human-friendly label, such as Tailscale"`
	URL   string `json:"url" doc:"Full reachable URL"`
	Kind  string `json:"kind" enum:"private,public" doc:"Whether this address is reachable only on your private network or publicly"`
}

// RemoteAccessStatus summarizes active remote access state and reachable URLs.
type RemoteAccessStatus struct {
	Configured         bool                  `json:"configured"`
	Provider           string                `json:"provider,omitempty" doc:"Active provider ID, such as tailscale, headscale, wireguard, pangolin or netbird"`
	HeadscaleRole      string                `json:"headscale_role,omitempty" enum:"client,control_plane" doc:"For headscale: client or control_plane"`
	HeadplaneEnabled   bool                  `json:"headplane_enabled,omitempty" doc:"For headscale control_plane: whether Headplane web UI is enabled"`
	Hostname           string                `json:"hostname,omitempty" doc:"Node hostname on the private network"`
	State              string                `json:"state" enum:"not_configured,connected,connecting,needs_admin,disconnected,error"`
	Addresses          []RemoteAccessAddress `json:"addresses"`
	ExistingTailscaled bool                  `json:"existing_tailscaled,omitempty" doc:"True when an existing host tailscaled daemon was detected"`
}

func addHomeStatus(r *routes) {
	backups := r.BackupsStatus
	if backups == nil {
		backups = func(context.Context) (BackupStatus, error) {
			return BackupStatus{State: "not_configured"}, nil
		}
	}
	add(r, admins, huma.Operation{
		OperationID: "get-backups-status",
		Method:      http.MethodGet,
		Path:        "/api/v1/backups/status",
		Summary:     "Read a summary of backup health and the latest verified snapshot",
	}, func(ctx context.Context, _ *none) (*struct{ Body BackupStatus }, error) {
		status, err := backups(ctx)
		if err != nil {
			return nil, err
		}
		if status.State == "" {
			status.State = "not_configured"
		}
		return &struct{ Body BackupStatus }{Body: status}, nil
	})

	remote := r.RemoteAccessStatus
	if remote == nil && r.RemoteAccess != nil {
		ctrl := r.RemoteAccess
		remote = func(ctx context.Context) (RemoteAccessStatus, error) {
			snap, err := ctrl.Snapshot(ctx)
			if err != nil {
				return RemoteAccessStatus{}, err
			}
			return toRemoteAccessStatus(snap), nil
		}
	}
	if remote == nil {
		remote = func(context.Context) (RemoteAccessStatus, error) {
			return RemoteAccessStatus{State: "not_configured", Addresses: []RemoteAccessAddress{}}, nil
		}
	}
	add(r, signedIn, huma.Operation{
		OperationID: "get-remote-access-status",
		Method:      http.MethodGet,
		Path:        "/api/v1/remote-access/status",
		Summary:     "Read remote access connection state and reachable addresses",
	}, func(ctx context.Context, _ *none) (*struct{ Body RemoteAccessStatus }, error) {
		status, err := remote(ctx)
		if err != nil {
			return nil, err
		}
		if status.State == "" {
			status.State = "not_configured"
		}
		if status.Addresses == nil {
			status.Addresses = []RemoteAccessAddress{}
		}
		return &struct{ Body RemoteAccessStatus }{Body: status}, nil
	})
}
