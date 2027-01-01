package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/settings"
)

// ServerSettings describes homelab-wide appearance and identity settings.
type ServerSettings struct {
	ServerName      string     `json:"server_name" doc:"Name that an admin typed in with an earlier version. Every page shows the hostname instead"`
	DefaultTheme    string     `json:"default_theme" enum:"system,light,dark" doc:"Default theme for accounts that follow the server default"`
	DefaultBackdrop string     `json:"default_backdrop" enum:"mist,rose,slate,graphite" doc:"Default Liquid Glass ambient backdrop preset"`
	UpdatedAt       *time.Time `json:"updated_at,omitempty" doc:"When server settings were last saved"`
}

// ServerSettingsPatch updates one or more server-wide settings.
type ServerSettingsPatch struct {
	ServerName      *string `json:"server_name,omitempty" maxLength:"64"`
	DefaultTheme    *string `json:"default_theme,omitempty" enum:"system,light,dark"`
	DefaultBackdrop *string `json:"default_backdrop,omitempty" enum:"mist,rose,slate,graphite"`
}

// WidgetPref configures one customizable Home screen widget.
type WidgetPref struct {
	ID      string `json:"id" enum:"apps,cpu,memory,storage,network,backups,addresses,activity,alerts"`
	Visible bool   `json:"visible"`
	Size    string `json:"size" enum:"compact,wide"`
}

// AccountPreferences holds per-account UI and Home customization settings.
type AccountPreferences struct {
	Theme               string       `json:"theme" enum:"system,light,dark"`
	Backdrop            string       `json:"backdrop" enum:",mist,rose,slate,graphite" doc:"Empty string inherits the server default backdrop"`
	HomeLayout          []WidgetPref `json:"home_layout" doc:"Ordered widget list. Empty uses the curated default layout"`
	OnboardingCompleted bool         `json:"onboarding_completed"`
	UpdatedAt           *time.Time   `json:"updated_at,omitempty"`
}

// SavePreferencesInput replaces the signed-in person's preferences.
type SavePreferencesInput struct {
	Theme               string       `json:"theme" enum:"system,light,dark"`
	Backdrop            string       `json:"backdrop" enum:",mist,rose,slate,graphite"`
	HomeLayout          []WidgetPref `json:"home_layout"`
	OnboardingCompleted bool         `json:"onboarding_completed"`
}

func toServerSettings(s settings.ServerSettings) ServerSettings {
	out := ServerSettings{
		ServerName:      s.ServerName,
		DefaultTheme:    s.DefaultTheme,
		DefaultBackdrop: s.DefaultBackdrop,
	}
	if !s.UpdatedAt.IsZero() {
		t := s.UpdatedAt
		out.UpdatedAt = &t
	}
	return out
}

func toAccountPreferences(p settings.AccountPreferences) AccountPreferences {
	layout := make([]WidgetPref, len(p.HomeLayout))
	for i, w := range p.HomeLayout {
		layout[i] = WidgetPref{ID: w.ID, Visible: w.Visible, Size: w.Size}
	}
	out := AccountPreferences{
		Theme:               p.Theme,
		Backdrop:            p.Backdrop,
		HomeLayout:          layout,
		OnboardingCompleted: p.OnboardingCompleted,
	}
	if !p.UpdatedAt.IsZero() {
		t := p.UpdatedAt
		out.UpdatedAt = &t
	}
	return out
}

func addSettings(r *routes) {
	s := r.Settings

	add(r, signedIn, huma.Operation{
		OperationID: "get-server-settings",
		Method:      http.MethodGet,
		Path:        "/api/v1/settings",
		Summary:     "Read server-wide settings",
	}, func(ctx context.Context, _ *none) (*struct{ Body ServerSettings }, error) {
		if s == nil {
			return &struct{ Body ServerSettings }{Body: toServerSettings(settings.DefaultServerSettings())}, nil
		}
		cur, err := s.Server(ctx)
		if err != nil {
			return nil, err
		}
		return &struct{ Body ServerSettings }{Body: toServerSettings(cur)}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "update-server-settings",
		Method:      http.MethodPatch,
		Path:        "/api/v1/settings",
		Summary:     "Update server-wide settings",
	}, func(ctx context.Context, in *struct{ Body ServerSettingsPatch }) (*struct{ Body ServerSettings }, error) {
		if s == nil {
			return nil, &Problem{status: http.StatusServiceUnavailable, Code: "settings_unavailable"}
		}
		updated, err := s.UpdateServer(ctx, settings.ServerPatch{
			ServerName:      in.Body.ServerName,
			DefaultTheme:    in.Body.DefaultTheme,
			DefaultBackdrop: in.Body.DefaultBackdrop,
		})
		if err != nil {
			return nil, err
		}
		return &struct{ Body ServerSettings }{Body: toServerSettings(updated)}, nil
	})

	add(r, signedIn, huma.Operation{
		OperationID: "get-my-preferences",
		Method:      http.MethodGet,
		Path:        "/api/v1/me/preferences",
		Summary:     "Read the signed-in account's UI and Home layout preferences",
	}, func(ctx context.Context, _ *none) (*struct{ Body AccountPreferences }, error) {
		if s == nil {
			return &struct{ Body AccountPreferences }{Body: toAccountPreferences(settings.DefaultAccountPreferences())}, nil
		}
		prefs, err := s.Preferences(ctx, callerOf(ctx).session.Account.ID)
		if err != nil {
			return nil, err
		}
		return &struct{ Body AccountPreferences }{Body: toAccountPreferences(prefs)}, nil
	})

	add(r, signedIn, huma.Operation{
		OperationID: "save-my-preferences",
		Method:      http.MethodPut,
		Path:        "/api/v1/me/preferences",
		Summary:     "Save the signed-in account's UI and Home layout preferences",
	}, func(ctx context.Context, in *struct{ Body SavePreferencesInput }) (*struct{ Body AccountPreferences }, error) {
		if s == nil {
			return nil, &Problem{status: http.StatusServiceUnavailable, Code: "settings_unavailable"}
		}
		layout := make([]settings.WidgetPref, len(in.Body.HomeLayout))
		for i, w := range in.Body.HomeLayout {
			layout[i] = settings.WidgetPref{ID: w.ID, Visible: w.Visible, Size: w.Size}
		}
		saved, err := s.SavePreferences(ctx, callerOf(ctx).session.Account.ID, settings.AccountPreferences{
			Theme:               in.Body.Theme,
			Backdrop:            in.Body.Backdrop,
			HomeLayout:          layout,
			OnboardingCompleted: in.Body.OnboardingCompleted,
		})
		if err != nil {
			return nil, err
		}
		return &struct{ Body AccountPreferences }{Body: toAccountPreferences(saved)}, nil
	})
}
