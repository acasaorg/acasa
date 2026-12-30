// Package appstore manages the acasa App Store catalogue, installed app stacks
// (curated, override, and standalone custom multi-file Compose + .env), rollback
// snapshots, portable config export/import, and OCI registry digest checks.
package appstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/acasaorg/acasa/internal/apps"
	"github.com/acasaorg/acasa/internal/appstore/store"
	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/database"
)

// Error is a typed app store failure with a stable API error code.
type Error struct {
	Code    string
	Message string
}

// Error implements error.
func (e *Error) Error() string {
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

var (
	// ErrNotFound is returned when an app does not exist in the store or installed list.
	ErrNotFound = &Error{Code: "app_not_found"}
	// ErrAlreadyInstalled is returned when trying to install an already-installed app ID.
	ErrAlreadyInstalled = &Error{Code: "app_already_installed"}
	// ErrInvalidAppID is returned for malformed app IDs.
	ErrInvalidAppID = &Error{Code: "invalid_app_id"}
	// ErrInvalidAutoUpdate is returned for an unknown auto-update policy.
	ErrInvalidAutoUpdate = &Error{Code: "invalid_auto_update"}
	// ErrInvalidEnv is returned when .env fails syntax or reserved-variable checks.
	ErrInvalidEnv = &Error{Code: "invalid_env"}
	// ErrInvalidCompose is returned when a Compose stack fails compose-go validation.
	ErrInvalidCompose = &Error{Code: "invalid_compose"}
	// ErrCapabilitiesUnconfirmed is returned when custom Compose requests elevated host capabilities without confirmation.
	ErrCapabilitiesUnconfirmed = &Error{Code: "capabilities_confirmation_required"}
	// ErrNoRollback is returned when an app has no previous snapshot to roll back to.
	ErrNoRollback = &Error{Code: "no_rollback_available"}
	// ErrInvalidBundle is returned when an imported config bundle is malformed.
	ErrInvalidBundle = &Error{Code: "invalid_import_bundle"}

	validAppID = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

// Supported app sources, Compose modes, and auto-update policies.
const (
	SourceCatalogue = "catalogue"
	SourceCustom    = "custom"

	ModeCurated  = "curated"
	ModeOverride = "override"
	ModeCustom   = "custom"

	AutoUpdateSafe     = "safe"
	AutoUpdateSecurity = "security"
	AutoUpdateManual   = "manual"
)

// InstalledStack is one installed app persisted in acasa.db.
type InstalledStack struct {
	ID              string             `json:"id"`
	Name            string             `json:"name"`
	Source          string             `json:"source"`
	Mode            string             `json:"mode"`
	Version         string             `json:"version"`
	AutoUpdate      string             `json:"auto_update"`
	EnvText         string             `json:"env_text"`
	ComposeFiles    []apps.ComposeFile `json:"compose_files"`
	GitHubRepo      string             `json:"github_repo,omitempty"`
	PreviousVersion string             `json:"previous_version,omitempty"`
	HasRollback     bool               `json:"has_rollback"`
	InstalledAt     time.Time          `json:"installed_at"`
	UpdatedAt       time.Time          `json:"updated_at"`
}

// InstallInput configures an installation from the curated catalogue.
type InstallInput struct {
	EnvText      string
	ComposeFiles []apps.ComposeFile
	AutoUpdate   string
}

// CustomAppInput defines a standalone custom app installed outside the catalogue.
type CustomAppInput struct {
	ID                  string
	Name                string
	EnvText             string
	ComposeFiles        []apps.ComposeFile
	AutoUpdate          string
	GitHubRepo          string
	ConfirmCapabilities bool
}

// ConfigInput updates an installed app's .env, Compose layers, and update policy.
type ConfigInput struct {
	EnvText             string
	ComposeFiles        []apps.ComposeFile
	AutoUpdate          string
	ConfirmCapabilities bool
	ResetToCurated      bool
}

// ExportBundle is a portable archive of all installed app configs (.env + Compose).
type ExportBundle struct {
	Format     string           `json:"format"`
	ExportedAt time.Time        `json:"exported_at"`
	Apps       []InstalledStack `json:"apps"`
}

// Service coordinates the app catalogue and persisted installed app stacks.
type Service struct {
	db  *database.DB
	now func() time.Time

	mu     sync.RWMutex
	bundle catalogue.StoreBundle
	byID   map[string]catalogue.StoreApp
}

// New creates a Service backed by acasa.db and the embedded starter catalogue.
func New(db *database.DB) (*Service, error) {
	bundle, err := catalogue.LoadStarterBundle()
	if err != nil {
		return nil, err
	}
	s := &Service{db: db, now: time.Now}
	s.SetBundle(bundle)
	return s, nil
}

// SetBundle replaces the active catalogue bundle in memory.
func (s *Service) SetBundle(bundle catalogue.StoreBundle) {
	byID := make(map[string]catalogue.StoreApp, len(bundle.Apps))
	for _, a := range bundle.Apps {
		byID[a.App.ID] = a
	}
	s.mu.Lock()
	s.bundle = bundle
	s.byID = byID
	s.mu.Unlock()
}

// CatalogueApps returns a copy of every curated app in the active catalogue.
func (s *Service) CatalogueApps() []catalogue.StoreApp {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.bundle.Apps)
}

// CatalogueApp looks up a single curated app by ID.
func (s *Service) CatalogueApp(id string) (catalogue.StoreApp, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.byID[id]
	return a, ok
}

// ListInstalled returns all installed app stacks ordered by name.
func (s *Service) ListInstalled(ctx context.Context) ([]InstalledStack, error) {
	rows, err := store.New(s.db.Read()).ListAppStacks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]InstalledStack, len(rows))
	for i, row := range rows {
		out[i] = rowToStack(row)
	}
	return out, nil
}

// GetInstalled looks up one installed app stack by ID.
func (s *Service) GetInstalled(ctx context.Context, id string) (InstalledStack, error) {
	row, err := store.New(s.db.Read()).GetAppStack(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return InstalledStack{}, ErrNotFound
	}
	if err != nil {
		return InstalledStack{}, err
	}
	return rowToStack(row), nil
}

// InspectCompose validates .env and multi-file Compose layers and returns their
// merged services, images, and capability warnings without mutating state.
func (s *Service) InspectCompose(ctx context.Context, id string, composeFiles []apps.ComposeFile, envText string) (apps.CapabilityReport, error) {
	entries, err := apps.ParseEnv(envText)
	if err != nil {
		return apps.CapabilityReport{}, &Error{Code: ErrInvalidEnv.Code, Message: err.Error()}
	}
	report, err := apps.InspectCustomCompose(ctx, id, composeFiles, apps.EnvMap(entries))
	if err != nil {
		return apps.CapabilityReport{}, &Error{Code: ErrInvalidCompose.Code, Message: err.Error()}
	}
	return report, nil
}

// InstallFromCatalogue installs a curated app, pre-populating envDefaults and
// generated autoSecrets into .env.
func (s *Service) InstallFromCatalogue(ctx context.Context, id string, in InstallInput) (InstalledStack, error) {
	cat, ok := s.CatalogueApp(id)
	if !ok {
		return InstalledStack{}, ErrNotFound
	}
	policy := in.AutoUpdate
	if policy == "" {
		policy = AutoUpdateSafe
	}
	if !isValidAutoUpdate(policy) {
		return InstalledStack{}, ErrInvalidAutoUpdate
	}

	envText := in.EnvText
	if strings.TrimSpace(envText) == "" {
		envText = buildDefaultEnv(cat.App)
	}
	entries, err := apps.ParseEnv(envText)
	if err != nil {
		return InstalledStack{}, &Error{Code: ErrInvalidEnv.Code, Message: err.Error()}
	}
	formattedEnv := apps.FormatEnv(entries)

	composeFiles := in.ComposeFiles
	if len(composeFiles) == 0 {
		composeFiles = []apps.ComposeFile{{Name: "compose.yaml", Content: cat.ComposeYAML}}
	}
	if _, err := apps.InspectCustomCompose(ctx, id, composeFiles, apps.EnvMap(entries)); err != nil {
		return InstalledStack{}, &Error{Code: ErrInvalidCompose.Code, Message: err.Error()}
	}
	mode := detectMode(SourceCatalogue, cat.ComposeYAML, composeFiles)

	rawCompose, err := json.Marshal(composeFiles)
	if err != nil {
		return InstalledStack{}, err
	}
	now := s.now().UTC().Truncate(time.Second)

	var created InstalledStack
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		if _, err := q.GetAppStack(ctx, id); err == nil {
			return ErrAlreadyInstalled
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := q.UpsertAppStack(ctx, store.UpsertAppStackParams{
			ID:                  id,
			Name:                cat.App.Name,
			Source:              SourceCatalogue,
			Mode:                mode,
			Version:             cat.App.Version,
			AutoUpdate:          policy,
			EnvText:             formattedEnv,
			ComposeFilesJson:    string(rawCompose),
			GithubRepo:          cat.App.Source,
			PreviousVersion:     "",
			PreviousEnvText:     "",
			PreviousComposeJson: "[]",
			InstalledAt:         now.Unix(),
			UpdatedAt:           now.Unix(),
		}); err != nil {
			return err
		}
		created = InstalledStack{
			ID:           id,
			Name:         cat.App.Name,
			Source:       SourceCatalogue,
			Mode:         mode,
			Version:      cat.App.Version,
			AutoUpdate:   policy,
			EnvText:      formattedEnv,
			ComposeFiles: composeFiles,
			GitHubRepo:   cat.App.Source,
			InstalledAt:  now,
			UpdatedAt:    now,
		}
		return nil
	})
	return created, err
}

// CreateCustomApp installs a standalone custom multi-file Compose app.
func (s *Service) CreateCustomApp(ctx context.Context, in CustomAppInput) (InstalledStack, apps.CapabilityReport, error) {
	id := strings.TrimSpace(in.ID)
	if len(id) == 0 || len(id) > 48 || !validAppID.MatchString(id) {
		return InstalledStack{}, apps.CapabilityReport{}, ErrInvalidAppID
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = id
	}
	if len([]rune(name)) > 64 {
		return InstalledStack{}, apps.CapabilityReport{}, ErrInvalidAppID
	}
	policy := in.AutoUpdate
	if policy == "" {
		policy = AutoUpdateManual
	}
	if !isValidAutoUpdate(policy) {
		return InstalledStack{}, apps.CapabilityReport{}, ErrInvalidAutoUpdate
	}
	entries, err := apps.ParseEnv(in.EnvText)
	if err != nil {
		return InstalledStack{}, apps.CapabilityReport{}, &Error{Code: ErrInvalidEnv.Code, Message: err.Error()}
	}
	formattedEnv := apps.FormatEnv(entries)

	report, err := apps.InspectCustomCompose(ctx, id, in.ComposeFiles, apps.EnvMap(entries))
	if err != nil {
		return InstalledStack{}, apps.CapabilityReport{}, &Error{Code: ErrInvalidCompose.Code, Message: err.Error()}
	}
	if hasElevatedCapability(report.Warnings) && !in.ConfirmCapabilities {
		return InstalledStack{}, report, ErrCapabilitiesUnconfirmed
	}

	rawCompose, err := json.Marshal(in.ComposeFiles)
	if err != nil {
		return InstalledStack{}, report, err
	}
	now := s.now().UTC().Truncate(time.Second)

	var created InstalledStack
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		if _, err := q.GetAppStack(ctx, id); err == nil {
			return ErrAlreadyInstalled
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := q.UpsertAppStack(ctx, store.UpsertAppStackParams{
			ID:                  id,
			Name:                name,
			Source:              SourceCustom,
			Mode:                ModeCustom,
			Version:             "custom",
			AutoUpdate:          policy,
			EnvText:             formattedEnv,
			ComposeFilesJson:    string(rawCompose),
			GithubRepo:          strings.TrimSpace(in.GitHubRepo),
			PreviousVersion:     "",
			PreviousEnvText:     "",
			PreviousComposeJson: "[]",
			InstalledAt:         now.Unix(),
			UpdatedAt:           now.Unix(),
		}); err != nil {
			return err
		}
		created = InstalledStack{
			ID:           id,
			Name:         name,
			Source:       SourceCustom,
			Mode:         ModeCustom,
			Version:      "custom",
			AutoUpdate:   policy,
			EnvText:      formattedEnv,
			ComposeFiles: in.ComposeFiles,
			GitHubRepo:   strings.TrimSpace(in.GitHubRepo),
			InstalledAt:  now,
			UpdatedAt:    now,
		}
		return nil
	})
	return created, report, err
}

// SaveConfig updates an installed app's .env, Compose layers, and update policy,
// saving the previous state as a rollback point.
func (s *Service) SaveConfig(ctx context.Context, id string, in ConfigInput) (InstalledStack, apps.CapabilityReport, error) {
	if in.AutoUpdate != "" && !isValidAutoUpdate(in.AutoUpdate) {
		return InstalledStack{}, apps.CapabilityReport{}, ErrInvalidAutoUpdate
	}
	entries, err := apps.ParseEnv(in.EnvText)
	if err != nil {
		return InstalledStack{}, apps.CapabilityReport{}, &Error{Code: ErrInvalidEnv.Code, Message: err.Error()}
	}
	formattedEnv := apps.FormatEnv(entries)

	var updated InstalledStack
	var report apps.CapabilityReport
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		cur, err := q.GetAppStack(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		composeFiles := in.ComposeFiles
		cat, hasCat := s.CatalogueApp(id)
		if in.ResetToCurated && hasCat {
			composeFiles = []apps.ComposeFile{{Name: "compose.yaml", Content: cat.ComposeYAML}}
		}
		if len(composeFiles) == 0 {
			composeFiles = decodeComposeFiles(cur.ComposeFilesJson)
		}

		report, err = apps.InspectCustomCompose(ctx, id, composeFiles, apps.EnvMap(entries))
		if err != nil {
			return &Error{Code: ErrInvalidCompose.Code, Message: err.Error()}
		}
		mode := ModeCustom
		version := cur.Version
		if cur.Source == SourceCatalogue && hasCat {
			mode = detectMode(SourceCatalogue, cat.ComposeYAML, composeFiles)
			if in.ResetToCurated {
				version = cat.App.Version
			}
		}
		if mode != ModeCurated && hasElevatedCapability(report.Warnings) && !in.ConfirmCapabilities {
			return ErrCapabilitiesUnconfirmed
		}

		policy := cur.AutoUpdate
		if in.AutoUpdate != "" {
			policy = in.AutoUpdate
		}
		rawCompose, err := json.Marshal(composeFiles)
		if err != nil {
			return err
		}
		now := s.now().UTC().Truncate(time.Second)

		if err := q.UpsertAppStack(ctx, store.UpsertAppStackParams{
			ID:                  cur.ID,
			Name:                cur.Name,
			Source:              cur.Source,
			Mode:                mode,
			Version:             version,
			AutoUpdate:          policy,
			EnvText:             formattedEnv,
			ComposeFilesJson:    string(rawCompose),
			GithubRepo:          cur.GithubRepo,
			PreviousVersion:     cur.Version,
			PreviousEnvText:     cur.EnvText,
			PreviousComposeJson: cur.ComposeFilesJson,
			InstalledAt:         cur.InstalledAt,
			UpdatedAt:           now.Unix(),
		}); err != nil {
			return err
		}
		updated = InstalledStack{
			ID:              cur.ID,
			Name:            cur.Name,
			Source:          cur.Source,
			Mode:            mode,
			Version:         version,
			AutoUpdate:      policy,
			EnvText:         formattedEnv,
			ComposeFiles:    composeFiles,
			GitHubRepo:      cur.GithubRepo,
			PreviousVersion: cur.Version,
			HasRollback:     true,
			InstalledAt:     time.Unix(cur.InstalledAt, 0).UTC(),
			UpdatedAt:       now,
		}
		return nil
	})
	return updated, report, err
}

// Rollback restores an installed app's previous version, .env, and Compose files.
func (s *Service) Rollback(ctx context.Context, id string) (InstalledStack, error) {
	var rolled InstalledStack
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		cur, err := q.GetAppStack(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cur.PreviousVersion == "" {
			return ErrNoRollback
		}
		prevFiles := decodeComposeFiles(cur.PreviousComposeJson)
		mode := ModeCustom
		if cur.Source == SourceCatalogue {
			if cat, ok := s.CatalogueApp(id); ok {
				mode = detectMode(SourceCatalogue, cat.ComposeYAML, prevFiles)
			}
		}
		now := s.now().UTC().Truncate(time.Second)
		if err := q.UpsertAppStack(ctx, store.UpsertAppStackParams{
			ID:                  cur.ID,
			Name:                cur.Name,
			Source:              cur.Source,
			Mode:                mode,
			Version:             cur.PreviousVersion,
			AutoUpdate:          cur.AutoUpdate,
			EnvText:             cur.PreviousEnvText,
			ComposeFilesJson:    cur.PreviousComposeJson,
			GithubRepo:          cur.GithubRepo,
			PreviousVersion:     "",
			PreviousEnvText:     "",
			PreviousComposeJson: "[]",
			InstalledAt:         cur.InstalledAt,
			UpdatedAt:           now.Unix(),
		}); err != nil {
			return err
		}
		rolled = InstalledStack{
			ID:           cur.ID,
			Name:         cur.Name,
			Source:       cur.Source,
			Mode:         mode,
			Version:      cur.PreviousVersion,
			AutoUpdate:   cur.AutoUpdate,
			EnvText:      cur.PreviousEnvText,
			ComposeFiles: prevFiles,
			GitHubRepo:   cur.GithubRepo,
			HasRollback:  false,
			InstalledAt:  time.Unix(cur.InstalledAt, 0).UTC(),
			UpdatedAt:    now,
		}
		return nil
	})
	return rolled, err
}

// Uninstall removes an installed app stack from acasa.db.
func (s *Service) Uninstall(ctx context.Context, id string) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		n, err := store.New(tx).DeleteAppStack(ctx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// ExportConfigs returns a portable bundle containing every installed app's
// metadata, .env, and Compose files.
func (s *Service) ExportConfigs(ctx context.Context) (ExportBundle, error) {
	list, err := s.ListInstalled(ctx)
	if err != nil {
		return ExportBundle{}, err
	}
	return ExportBundle{
		Format:     "acasa-app-configs-v1",
		ExportedAt: s.now().UTC().Truncate(time.Second),
		Apps:       list,
	}, nil
}

// ImportConfigs validates and restores a portable ExportBundle into acasa.db.
func (s *Service) ImportConfigs(ctx context.Context, bundle ExportBundle, confirmCapabilities bool) (int, error) {
	if bundle.Format != "acasa-app-configs-v1" {
		return 0, ErrInvalidBundle
	}
	if len(bundle.Apps) > 64 {
		return 0, ErrInvalidBundle
	}
	now := s.now().UTC().Truncate(time.Second)

	type prepared struct {
		params store.UpsertAppStackParams
	}
	batch := make([]prepared, 0, len(bundle.Apps))
	for _, app := range bundle.Apps {
		if len(app.ID) == 0 || len(app.ID) > 48 || !validAppID.MatchString(app.ID) {
			return 0, ErrInvalidAppID
		}
		entries, err := apps.ParseEnv(app.EnvText)
		if err != nil {
			return 0, &Error{Code: ErrInvalidEnv.Code, Message: err.Error()}
		}
		report, err := apps.InspectCustomCompose(ctx, app.ID, app.ComposeFiles, apps.EnvMap(entries))
		if err != nil {
			return 0, &Error{Code: ErrInvalidCompose.Code, Message: err.Error()}
		}
		if hasElevatedCapability(report.Warnings) && !confirmCapabilities {
			return 0, ErrCapabilitiesUnconfirmed
		}
		source := app.Source
		if source != SourceCatalogue && source != SourceCustom {
			source = SourceCustom
		}
		policy := app.AutoUpdate
		if !isValidAutoUpdate(policy) {
			policy = AutoUpdateManual
		}
		mode := ModeCustom
		if source == SourceCatalogue {
			if cat, ok := s.CatalogueApp(app.ID); ok {
				mode = detectMode(SourceCatalogue, cat.ComposeYAML, app.ComposeFiles)
			}
		}
		rawCompose, err := json.Marshal(app.ComposeFiles)
		if err != nil {
			return 0, err
		}
		name := strings.TrimSpace(app.Name)
		if name == "" {
			name = app.ID
		}
		version := strings.TrimSpace(app.Version)
		if version == "" {
			version = "custom"
		}
		batch = append(batch, prepared{
			params: store.UpsertAppStackParams{
				ID:                  app.ID,
				Name:                name,
				Source:              source,
				Mode:                mode,
				Version:             version,
				AutoUpdate:          policy,
				EnvText:             apps.FormatEnv(entries),
				ComposeFilesJson:    string(rawCompose),
				GithubRepo:          strings.TrimSpace(app.GitHubRepo),
				PreviousVersion:     "",
				PreviousEnvText:     "",
				PreviousComposeJson: "[]",
				InstalledAt:         now.Unix(),
				UpdatedAt:           now.Unix(),
			},
		})
	}

	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		for _, item := range batch {
			if err := q.UpsertAppStack(ctx, item.params); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(batch), nil
}

func buildDefaultEnv(manifest catalogue.StoreAppManifest) string {
	entries := make([]apps.EnvEntry, 0, len(manifest.EnvDefaults)+len(manifest.AutoSecrets))
	for _, d := range manifest.EnvDefaults {
		entries = append(entries, apps.EnvEntry{Key: d.Key, Value: d.Default})
	}
	for _, sec := range manifest.AutoSecrets {
		entries = append(entries, apps.EnvEntry{Key: sec.Key, Value: rand.Text() + rand.Text()})
	}
	return apps.FormatEnv(entries)
}

func detectMode(source, curatedCompose string, files []apps.ComposeFile) string {
	if source != SourceCatalogue {
		return ModeCustom
	}
	var base string
	for _, f := range files {
		if f.Name == "compose.yaml" {
			base = f.Content
			break
		}
	}
	if strings.TrimSpace(base) != strings.TrimSpace(curatedCompose) {
		return ModeCustom
	}
	if len(files) > 1 {
		return ModeOverride
	}
	return ModeCurated
}

func hasElevatedCapability(warnings []apps.CapabilityWarning) bool {
	for _, w := range warnings {
		switch w.Kind {
		case "privileged", "host_network", "docker_socket", "cap_add", "device":
			return true
		}
	}
	return false
}

func isValidAutoUpdate(v string) bool {
	return v == AutoUpdateSafe || v == AutoUpdateSecurity || v == AutoUpdateManual
}

func decodeComposeFiles(raw string) []apps.ComposeFile {
	var files []apps.ComposeFile
	if err := json.Unmarshal([]byte(raw), &files); err != nil || files == nil {
		return []apps.ComposeFile{}
	}
	return files
}

func rowToStack(row store.AppStack) InstalledStack {
	return InstalledStack{
		ID:              row.ID,
		Name:            row.Name,
		Source:          row.Source,
		Mode:            row.Mode,
		Version:         row.Version,
		AutoUpdate:      row.AutoUpdate,
		EnvText:         row.EnvText,
		ComposeFiles:    decodeComposeFiles(row.ComposeFilesJson),
		GitHubRepo:      row.GithubRepo,
		PreviousVersion: row.PreviousVersion,
		HasRollback:     row.PreviousVersion != "",
		InstalledAt:     time.Unix(row.InstalledAt, 0).UTC(),
		UpdatedAt:       time.Unix(row.UpdatedAt, 0).UTC(),
	}
}

// DescribeError formats a friendly validation reason if err is a *Error.
func DescribeError(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return fmt.Sprintf("%s (%s)", e.Code, e.Message)
	}
	return err.Error()
}
