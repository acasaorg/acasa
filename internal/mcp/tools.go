package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/acasaorg/acasa/internal/activity"
	"github.com/acasaorg/acasa/internal/doctor"
	"github.com/acasaorg/acasa/internal/metrics"
	"github.com/acasaorg/acasa/internal/network"
	"github.com/acasaorg/acasa/internal/notifications"
	"github.com/acasaorg/acasa/internal/storage"
)

// DiagnosticDeps holds the exact same service functions used by the HTTP API
// so MCP tools never invent a second access path.
type DiagnosticDeps struct {
	Doctor        doctor.Config
	Network       func(context.Context) (network.Status, error)
	Metrics       *metrics.Service
	Activity      *activity.Service
	Disks         func(context.Context) ([]storage.Disk, error)
	Notifications *notifications.Service
}

// RegisterDiagnosticTools registers read-only troubleshooting tools on s.
func RegisterDiagnosticTools(s *Server, deps DiagnosticDeps) error {
	docCfg := deps.Doctor
	docCfg.SelfHealthy = true
	if deps.Network != nil && docCfg.Network == nil {
		docCfg.Network = deps.Network
	}

	tools := []Tool{
		{
			Name:        "get_health",
			Description: "Run acasa doctor health checks across acasad, hostd, installation, storage, database, network and system.",
			MinScope:    ScopeRead,
			Handler: func(ctx context.Context, _ json.RawMessage) (any, error) {
				return doctor.Run(ctx, docCfg), nil
			},
		},
		{
			Name:        "get_network",
			Description: "Inspect read-only host network interfaces, addresses, gateway, DNS and mDNS status.",
			MinScope:    ScopeRead,
			Handler: func(ctx context.Context, _ json.RawMessage) (any, error) {
				if deps.Network == nil {
					return nil, NewToolError("unavailable", "network inspection is not configured")
				}
				return deps.Network(ctx)
			},
		},
		{
			Name:        "get_metrics",
			Description: "Read recent server CPU, temperature, memory, disk and network metrics.",
			MinScope:    ScopeRead,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"hours": map[string]any{"type": "integer", "minimum": 1, "maximum": 168, "description": "How many hours back (default 1)"},
				},
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				if deps.Metrics == nil {
					return nil, NewToolError("unavailable", "metrics service is not configured")
				}
				var args struct {
					Hours int `json:"hours"`
				}
				_ = json.Unmarshal(raw, &args)
				hours := args.Hours
				if hours <= 0 {
					hours = 1
				}
				if hours > 168 {
					hours = 168
				}
				step, samples, err := deps.Metrics.Past(ctx, time.Duration(hours)*time.Hour)
				if err != nil {
					return nil, err
				}
				out := make([]map[string]any, len(samples))
				for i, smp := range samples {
					row := map[string]any{"at": smp.At.UTC()}
					if !math.IsNaN(smp.Values[metrics.CPU]) {
						row["cpu_percent"] = math.Round(smp.Values[metrics.CPU]*10) / 10
					}
					if !math.IsNaN(smp.Values[metrics.Temperature]) {
						row["temperature_celsius"] = math.Round(smp.Values[metrics.Temperature]*10) / 10
					}
					if !math.IsNaN(smp.Values[metrics.MemoryUsed]) {
						row["memory_used_bytes"] = math.Round(smp.Values[metrics.MemoryUsed])
					}
					if !math.IsNaN(smp.Values[metrics.MemoryTotal]) {
						row["memory_total_bytes"] = math.Round(smp.Values[metrics.MemoryTotal])
					}
					if !math.IsNaN(smp.Values[metrics.DiskUsed]) {
						row["disk_used_bytes"] = math.Round(smp.Values[metrics.DiskUsed])
					}
					if !math.IsNaN(smp.Values[metrics.DiskTotal]) {
						row["disk_total_bytes"] = math.Round(smp.Values[metrics.DiskTotal])
					}
					out[i] = row
				}
				return map[string]any{"step_seconds": int64(step.Seconds()), "samples": out}, nil
			},
		},
		{
			Name:        "list_activity",
			Description: "Read recent server activity entries (admin changes and background jobs).",
			MinScope:    ScopeRead,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"before": map[string]any{"type": "string", "description": "Optional cursor from an earlier page"},
					"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "description": "Maximum entries to return (default 25)"},
				},
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				if deps.Activity == nil {
					return nil, NewToolError("unavailable", "activity service is not configured")
				}
				var args struct {
					Before string `json:"before"`
					Limit  int    `json:"limit"`
				}
				_ = json.Unmarshal(raw, &args)
				limit := args.Limit
				if limit <= 0 {
					limit = 25
				}
				if limit > 100 {
					limit = 100
				}
				page, err := deps.Activity.List(ctx, args.Before, limit)
				if errors.Is(err, activity.ErrBadPosition) {
					return nil, NewToolError("bad_request", "invalid pagination cursor")
				}
				if errors.Is(err, activity.ErrHostDown) {
					return nil, NewToolError("host_unavailable", "acasa-hostd is unavailable")
				}
				return page, err
			},
		},
		{
			Name:        "list_disks",
			Description: "List detected storage disks, partitions, mountpoints and filesystems (read-only).",
			MinScope:    ScopeRead,
			Handler: func(ctx context.Context, _ json.RawMessage) (any, error) {
				if deps.Disks == nil {
					return nil, NewToolError("unavailable", "storage listing is not configured")
				}
				disks, err := deps.Disks(ctx)
				if err != nil {
					return nil, err
				}
				return map[string]any{"disks": disks}, nil
			},
		},
		{
			Name:        "list_alerts",
			Description: "List recent server-level health alerts (excludes personal member alerts).",
			MinScope:    ScopeRead,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "description": "Maximum alerts to return (default 50)"},
				},
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				if deps.Notifications == nil {
					return nil, NewToolError("unavailable", "notifications service is not configured")
				}
				var args struct {
					Limit int `json:"limit"`
				}
				_ = json.Unmarshal(raw, &args)
				limit := args.Limit
				if limit <= 0 {
					limit = 50
				}
				if limit > 200 {
					limit = 200
				}
				all, err := deps.Notifications.ListAlerts(ctx, notifications.ServerAlerts, limit)
				if err != nil {
					return nil, err
				}
				// Expose server-wide alerts only; never leak personal member alerts.
				serverOnly := make([]notifications.Alert, 0, len(all))
				for _, a := range all {
					if a.AccountID == "" {
						serverOnly = append(serverOnly, a)
					}
				}
				return map[string]any{"alerts": serverOnly}, nil
			},
		},
	}

	for _, t := range tools {
		if err := s.RegisterTool(t); err != nil {
			return err
		}
	}
	return nil
}
