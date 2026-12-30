// Package settings persists server-wide homelab settings and per-account UI
// preferences (theme, ambient backdrop, customizable Home layout, onboarding).
package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/settings/store"
)

// Error is a settings validation failure with a stable API code.
type Error struct {
	Code string
}

// Error implements error.
func (e *Error) Error() string { return e.Code }

var (
	// ErrInvalidServerName is returned when a server display name is invalid.
	ErrInvalidServerName = &Error{Code: "invalid_server_name"}
	// ErrInvalidTheme is returned when a theme name is not recognized.
	ErrInvalidTheme = &Error{Code: "invalid_theme"}
	// ErrInvalidBackdrop is returned when an ambient backdrop preset is unknown.
	ErrInvalidBackdrop = &Error{Code: "invalid_backdrop"}
	// ErrInvalidHomeLayout is returned when a Home widget layout is malformed.
	ErrInvalidHomeLayout = &Error{Code: "invalid_home_layout"}
)

const (
	maxServerNameRunes = 64
	maxHomeLayoutBytes = 4096
)

// Allowed themes and ambient Liquid Glass backdrop presets.
const (
	ThemeSystem = "system"
	ThemeLight  = "light"
	ThemeDark   = "dark"

	BackdropInherit  = ""
	BackdropMist     = "mist"
	BackdropRose     = "rose"
	BackdropSlate    = "slate"
	BackdropGraphite = "graphite"
)

// WidgetSize controls a Home widget's bento width.
const (
	SizeCompact = "compact"
	SizeWide    = "wide"
)

var validWidgets = map[string]struct{}{
	"apps":      {},
	"cpu":       {},
	"memory":    {},
	"storage":   {},
	"network":   {},
	"backups":   {},
	"addresses": {},
	"activity":  {},
	"alerts":    {},
}

// WidgetPref configures one widget on the customizable Home screen.
type WidgetPref struct {
	ID      string `json:"id"`
	Visible bool   `json:"visible"`
	Size    string `json:"size"`
}

// ServerSettings holds homelab-wide configuration shared across every device.
type ServerSettings struct {
	ServerName      string
	DefaultTheme    string
	DefaultBackdrop string
	UpdatedAt       time.Time
}

// ServerPatch updates one or more fields of ServerSettings.
type ServerPatch struct {
	ServerName      *string
	DefaultTheme    *string
	DefaultBackdrop *string
}

// AccountPreferences holds per-account UI and Home customization settings.
type AccountPreferences struct {
	Theme               string
	Backdrop            string
	HomeLayout          []WidgetPref
	OnboardingCompleted bool
	UpdatedAt           time.Time
}

// Service manages persisted server settings and per-account preferences.
type Service struct {
	db  *database.DB
	now func() time.Time
}

// New creates a Service backed by acasa.db.
func New(db *database.DB) *Service {
	return &Service{db: db, now: time.Now}
}

// DefaultServerSettings returns the defaults used before an admin customizes them.
func DefaultServerSettings() ServerSettings {
	return ServerSettings{
		ServerName:      "",
		DefaultTheme:    ThemeSystem,
		DefaultBackdrop: BackdropMist,
	}
}

// DefaultAccountPreferences returns the defaults for a newly created account.
func DefaultAccountPreferences() AccountPreferences {
	return AccountPreferences{
		Theme:               ThemeSystem,
		Backdrop:            BackdropInherit,
		HomeLayout:          []WidgetPref{},
		OnboardingCompleted: false,
	}
}

// Server returns the current server-wide settings, falling back to defaults.
func (s *Service) Server(ctx context.Context) (ServerSettings, error) {
	row, err := store.New(s.db.Read()).GetServerSettings(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultServerSettings(), nil
	}
	if err != nil {
		return ServerSettings{}, err
	}
	return ServerSettings{
		ServerName:      row.ServerName,
		DefaultTheme:    row.DefaultTheme,
		DefaultBackdrop: row.DefaultBackdrop,
		UpdatedAt:       time.Unix(row.UpdatedAt, 0).UTC(),
	}, nil
}

// UpdateServer validates and persists a patch to server-wide settings.
func (s *Service) UpdateServer(ctx context.Context, patch ServerPatch) (ServerSettings, error) {
	var updated ServerSettings
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		cur := DefaultServerSettings()
		if row, err := q.GetServerSettings(ctx); err == nil {
			cur.ServerName = row.ServerName
			cur.DefaultTheme = row.DefaultTheme
			cur.DefaultBackdrop = row.DefaultBackdrop
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		if patch.ServerName != nil {
			name, err := cleanServerName(*patch.ServerName)
			if err != nil {
				return err
			}
			cur.ServerName = name
		}
		if patch.DefaultTheme != nil {
			if !isValidTheme(*patch.DefaultTheme) {
				return ErrInvalidTheme
			}
			cur.DefaultTheme = *patch.DefaultTheme
		}
		if patch.DefaultBackdrop != nil {
			if !isValidBackdrop(*patch.DefaultBackdrop, false) {
				return ErrInvalidBackdrop
			}
			cur.DefaultBackdrop = *patch.DefaultBackdrop
		}

		now := s.now().UTC().Truncate(time.Second)
		if err := q.UpsertServerSettings(ctx, store.UpsertServerSettingsParams{
			ServerName:      cur.ServerName,
			DefaultTheme:    cur.DefaultTheme,
			DefaultBackdrop: cur.DefaultBackdrop,
			UpdatedAt:       now.Unix(),
		}); err != nil {
			return err
		}
		cur.UpdatedAt = now
		updated = cur
		return nil
	})
	return updated, err
}

// Preferences returns one account's persisted UI and Home preferences.
func (s *Service) Preferences(ctx context.Context, accountID string) (AccountPreferences, error) {
	row, err := store.New(s.db.Read()).GetAccountPreferences(ctx, accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultAccountPreferences(), nil
	}
	if err != nil {
		return AccountPreferences{}, err
	}
	layout := []WidgetPref{}
	if row.HomeLayout != "" {
		if err := json.Unmarshal([]byte(row.HomeLayout), &layout); err != nil {
			layout = []WidgetPref{}
		}
	}
	return AccountPreferences{
		Theme:               row.Theme,
		Backdrop:            row.Backdrop,
		HomeLayout:          layout,
		OnboardingCompleted: row.OnboardingCompleted != 0,
		UpdatedAt:           time.Unix(row.UpdatedAt, 0).UTC(),
	}, nil
}

// SavePreferences validates and stores one account's UI and Home preferences.
func (s *Service) SavePreferences(ctx context.Context, accountID string, prefs AccountPreferences) (AccountPreferences, error) {
	if !isValidTheme(prefs.Theme) {
		return AccountPreferences{}, ErrInvalidTheme
	}
	if !isValidBackdrop(prefs.Backdrop, true) {
		return AccountPreferences{}, ErrInvalidBackdrop
	}
	layout, rawLayout, err := validateHomeLayout(prefs.HomeLayout)
	if err != nil {
		return AccountPreferences{}, err
	}
	now := s.now().UTC().Truncate(time.Second)
	var done int64
	if prefs.OnboardingCompleted {
		done = 1
	}
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		return store.New(tx).UpsertAccountPreferences(ctx, store.UpsertAccountPreferencesParams{
			AccountID:           accountID,
			Theme:               prefs.Theme,
			Backdrop:            prefs.Backdrop,
			HomeLayout:          rawLayout,
			OnboardingCompleted: done,
			UpdatedAt:           now.Unix(),
		})
	})
	if err != nil {
		return AccountPreferences{}, err
	}
	return AccountPreferences{
		Theme:               prefs.Theme,
		Backdrop:            prefs.Backdrop,
		HomeLayout:          layout,
		OnboardingCompleted: prefs.OnboardingCompleted,
		UpdatedAt:           now,
	}, nil
}

func cleanServerName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if utf8.RuneCountInString(name) > maxServerNameRunes {
		return "", ErrInvalidServerName
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", ErrInvalidServerName
		}
	}
	return name, nil
}

func isValidTheme(v string) bool {
	return v == ThemeSystem || v == ThemeLight || v == ThemeDark
}

func isValidBackdrop(v string, allowInherit bool) bool {
	if allowInherit && v == BackdropInherit {
		return true
	}
	return v == BackdropMist || v == BackdropRose || v == BackdropSlate || v == BackdropGraphite
}

func validateHomeLayout(in []WidgetPref) ([]WidgetPref, string, error) {
	if len(in) == 0 {
		return []WidgetPref{}, "", nil
	}
	if len(in) > len(validWidgets) {
		return nil, "", ErrInvalidHomeLayout
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]WidgetPref, len(in))
	for i, w := range in {
		if _, ok := validWidgets[w.ID]; !ok {
			return nil, "", ErrInvalidHomeLayout
		}
		if _, dup := seen[w.ID]; dup {
			return nil, "", ErrInvalidHomeLayout
		}
		seen[w.ID] = struct{}{}
		size := w.Size
		if size == "" {
			size = SizeCompact
		}
		if size != SizeCompact && size != SizeWide {
			return nil, "", ErrInvalidHomeLayout
		}
		out[i] = WidgetPref{ID: w.ID, Visible: w.Visible, Size: size}
	}
	raw, err := json.Marshal(out)
	if err != nil || len(raw) > maxHomeLayoutBytes {
		return nil, "", ErrInvalidHomeLayout
	}
	return out, string(raw), nil
}
