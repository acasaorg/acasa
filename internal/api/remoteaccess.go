package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/metrics"
	"github.com/acasaorg/acasa/internal/remoteaccess"
)

// SystemSpecs summarizes the host server's hardware, OS, and uptime.
type SystemSpecs struct {
	Hostname         string `json:"hostname"`
	CPUModel         string `json:"cpu_model"`
	CPUCores         int    `json:"cpu_cores"`
	MemoryTotalBytes uint64 `json:"memory_total_bytes"`
	OSName           string `json:"os_name"`
	Kernel           string `json:"kernel"`
	Architecture     string `json:"architecture"`
	UptimeSeconds    uint64 `json:"uptime_seconds"`
	AcasaVersion     string `json:"acasa_version"`
}

// RemoteAccessProviderOption describes one provider in the Settings picker.
type RemoteAccessProviderOption struct {
	ID                   string `json:"id"`
	Name                 string `json:"name"`
	Status               string `json:"status" enum:"available,planned"`
	SupportsHTTPS        bool   `json:"supports_https"`
	SupportsControlPlane bool   `json:"supports_control_plane"`
	SupportsServices     bool   `json:"supports_services"`
}

// RemoteAccessConfigResponse is the admin view of remote access config and live state.
type RemoteAccessConfigResponse struct {
	Provider           string                       `json:"provider"`
	HeadscaleRole      string                       `json:"headscale_role" enum:"client,control_plane"`
	HeadplaneEnabled   bool                         `json:"headplane_enabled"`
	ControlURL         string                       `json:"control_url"`
	BaseDomain         string                       `json:"base_domain"`
	Hostname           string                       `json:"hostname"`
	UseServices        bool                         `json:"use_services"`
	AdvertiseTags      []string                     `json:"advertise_tags"`
	Enabled            bool                         `json:"enabled"`
	State              string                       `json:"state" enum:"not_configured,disconnected,connecting,needs_admin,connected,error"`
	Addresses          []RemoteAccessAddress        `json:"addresses"`
	ActionURL          string                       `json:"action_url,omitempty"`
	ErrorCode          string                       `json:"error_code,omitempty"`
	ExistingTailscaled bool                         `json:"existing_tailscaled"`
	UpdatedAt          *time.Time                   `json:"updated_at,omitempty"`
	Providers          []RemoteAccessProviderOption `json:"providers"`
}

// ConnectRemoteAccessRequest configures and connects a remote access provider.
// AuthKey is transient and never stored in SQLite or logged.
type ConnectRemoteAccessRequest struct {
	Provider         string   `json:"provider" doc:"Provider ID: tailscale or headscale (netbird and pangolin reserved)"`
	HeadscaleRole    string   `json:"headscale_role,omitempty" enum:"client,control_plane" doc:"For headscale: connect to existing server (client) or host control plane on this server"`
	HeadplaneEnabled bool     `json:"headplane_enabled,omitempty" doc:"For headscale control_plane: enable the bundled Headplane web admin UI"`
	ControlURL       string   `json:"control_url,omitempty" doc:"For headscale: HTTPS URL of the Headscale control server"`
	BaseDomain       string   `json:"base_domain,omitempty" doc:"For headscale control_plane: MagicDNS base domain (default acasa.internal)"`
	Hostname         string   `json:"hostname,omitempty" doc:"Node hostname on the private network (default acasa)"`
	AuthKey          string   `json:"auth_key,omitempty" doc:"Optional transient Tailscale auth key or Headscale pre-auth key (never stored)"`
	UseServices      bool     `json:"use_services,omitempty" doc:"For tailscale: opt-in Tailscale Services mode"`
	AdvertiseTags    []string `json:"advertise_tags,omitempty" doc:"For tailscale: optional ACL tags such as tag:acasa"`
	Password         string   `json:"password" maxLength:"1024" doc:"Of the admin who asks"`
}

// DisconnectRemoteAccessRequest turns remote access off.
type DisconnectRemoteAccessRequest struct {
	Password string `json:"password" maxLength:"1024" doc:"Of the admin who asks"`
}

// proveRemote brings the plan to acasa-hostd with the password of the admin.
func (r *routes) proveRemote(ctx context.Context, password string) remoteaccess.Prove {
	c := callerOf(ctx)
	return func(ctx context.Context, plan *hostdv1.SetRemoteAccess) error {
		return r.Accounts.Prove(ctx, c.session, c.address, password, &hostdv1.MakePlanRequest{
			Action: &hostdv1.MakePlanRequest_SetRemoteAccess{SetRemoteAccess: plan},
		})
	}
}

func toRemoteAccessStatus(snap remoteaccess.Snapshot) RemoteAccessStatus {
	addrs := make([]RemoteAccessAddress, 0, len(snap.Addresses))
	for _, a := range snap.Addresses {
		addrs = append(addrs, RemoteAccessAddress{
			Label: a.Label,
			URL:   a.URL,
			Kind:  a.Kind,
		})
	}
	return RemoteAccessStatus{
		Configured:         snap.Config.Provider != "",
		Provider:           snap.Config.Provider,
		HeadscaleRole:      snap.Config.HeadscaleRole,
		HeadplaneEnabled:   snap.Config.HeadplaneEnabled,
		Hostname:           snap.Config.Hostname,
		State:              snap.State,
		Addresses:          addrs,
		ExistingTailscaled: snap.ExistingTailscaled,
	}
}

func toRemoteAccessConfigResponse(snap remoteaccess.Snapshot) RemoteAccessConfigResponse {
	addrs := make([]RemoteAccessAddress, 0, len(snap.Addresses))
	for _, a := range snap.Addresses {
		addrs = append(addrs, RemoteAccessAddress{
			Label: a.Label,
			URL:   a.URL,
			Kind:  a.Kind,
		})
	}
	tags := snap.Config.AdvertiseTags
	if tags == nil {
		tags = []string{}
	}
	role := snap.Config.HeadscaleRole
	if role == "" {
		role = remoteaccess.HeadscaleRoleClient
	}
	var updatedAt *time.Time
	if !snap.Config.UpdatedAt.IsZero() && snap.Config.UpdatedAt.Unix() > 0 {
		t := snap.Config.UpdatedAt
		updatedAt = &t
	}
	rawProviders := remoteaccess.AvailableProviders()
	providers := make([]RemoteAccessProviderOption, 0, len(rawProviders))
	for _, p := range rawProviders {
		providers = append(providers, RemoteAccessProviderOption{
			ID:                   p.ID,
			Name:                 p.Name,
			Status:               p.Status,
			SupportsHTTPS:        p.SupportsHTTPS,
			SupportsControlPlane: p.SupportsControlPlane,
			SupportsServices:     p.SupportsServices,
		})
	}
	return RemoteAccessConfigResponse{
		Provider:           snap.Config.Provider,
		HeadscaleRole:      role,
		HeadplaneEnabled:   snap.Config.HeadplaneEnabled,
		ControlURL:         snap.Config.ControlURL,
		BaseDomain:         snap.Config.BaseDomain,
		Hostname:           snap.Config.Hostname,
		UseServices:        snap.Config.UseServices,
		AdvertiseTags:      tags,
		Enabled:            snap.Config.Enabled,
		State:              snap.State,
		Addresses:          addrs,
		ActionURL:          snap.ActionURL,
		ErrorCode:          snap.ErrorCode,
		ExistingTailscaled: snap.ExistingTailscaled,
		UpdatedAt:          updatedAt,
		Providers:          providers,
	}
}

func addRemoteAccessAndSpecs(r *routes) {
	specsFn := r.Specs
	if specsFn == nil {
		specsFn = metrics.ReadSpecs
	}
	add(r, signedIn, huma.Operation{
		OperationID: "get-system-specs",
		Method:      http.MethodGet,
		Path:        "/api/v1/system/specs",
		Summary:     "Read server hardware, OS, and uptime specifications",
	}, func(_ context.Context, _ *none) (*struct{ Body SystemSpecs }, error) {
		s := specsFn()
		return &struct{ Body SystemSpecs }{Body: SystemSpecs{
			Hostname:         s.Hostname,
			CPUModel:         s.CPUModel,
			CPUCores:         s.CPUCores,
			MemoryTotalBytes: s.MemoryTotalBytes,
			OSName:           s.OSName,
			Kernel:           s.Kernel,
			Architecture:     s.Architecture,
			UptimeSeconds:    s.UptimeSeconds,
			AcasaVersion:     brand.Version(),
		}}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "get-remote-access-config",
		Method:      http.MethodGet,
		Path:        "/api/v1/remote-access/config",
		Summary:     "Read remote access provider configuration, available providers, and live state",
	}, func(ctx context.Context, _ *none) (*struct{ Body RemoteAccessConfigResponse }, error) {
		if r.RemoteAccess == nil {
			snap := remoteaccess.Snapshot{
				Config: remoteaccess.PersistedConfig{
					HeadscaleRole:    remoteaccess.HeadscaleRoleClient,
					HeadplaneEnabled: true,
					BaseDomain:       "acasa.internal",
					Hostname:         "acasa",
					AdvertiseTags:    []string{},
				},
				State:     remoteaccess.StateNotConfigured,
				Addresses: []remoteaccess.Address{},
			}
			return &struct{ Body RemoteAccessConfigResponse }{Body: toRemoteAccessConfigResponse(snap)}, nil
		}
		snap, err := r.RemoteAccess.Snapshot(ctx)
		if err != nil {
			return nil, problem(err)
		}
		return &struct{ Body RemoteAccessConfigResponse }{Body: toRemoteAccessConfigResponse(snap)}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "connect-remote-access",
		Method:      http.MethodPost,
		Path:        "/api/v1/remote-access/connect",
		Summary:     "Configure and connect Tailscale or Headscale remote access",
	}, func(ctx context.Context, in *struct{ Body ConnectRemoteAccessRequest }) (*struct{ Body RemoteAccessConfigResponse }, error) {
		if r.RemoteAccess == nil {
			return nil, problem(remoteaccess.ErrProviderSocketMissing)
		}
		snap, err := r.RemoteAccess.Connect(ctx, remoteaccess.ConnectInput{
			Provider:         in.Body.Provider,
			HeadscaleRole:    in.Body.HeadscaleRole,
			HeadplaneEnabled: in.Body.HeadplaneEnabled,
			ControlURL:       in.Body.ControlURL,
			BaseDomain:       in.Body.BaseDomain,
			Hostname:         in.Body.Hostname,
			AuthKey:          in.Body.AuthKey,
			UseServices:      in.Body.UseServices,
			AdvertiseTags:    in.Body.AdvertiseTags,
			Prove:            r.proveRemote(ctx, in.Body.Password),
		})
		if err != nil {
			return nil, problem(err)
		}
		return &struct{ Body RemoteAccessConfigResponse }{Body: toRemoteAccessConfigResponse(snap)}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "disconnect-remote-access",
		Method:      http.MethodPost,
		Path:        "/api/v1/remote-access/disconnect",
		Summary:     "Disconnect the active remote access provider",
	}, func(ctx context.Context, in *struct{ Body DisconnectRemoteAccessRequest }) (*struct{ Body RemoteAccessConfigResponse }, error) {
		if r.RemoteAccess == nil {
			return nil, problem(remoteaccess.ErrProviderSocketMissing)
		}
		snap, err := r.RemoteAccess.Disconnect(ctx, r.proveRemote(ctx, in.Body.Password))
		if err != nil {
			return nil, problem(err)
		}
		return &struct{ Body RemoteAccessConfigResponse }{Body: toRemoteAccessConfigResponse(snap)}, nil
	})
}
