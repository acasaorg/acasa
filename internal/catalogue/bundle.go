package catalogue

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

//go:embed starter_bundle.json
var starterBundleJSON []byte

// ChangelogEntry describes one release in an app's version timeline.
type ChangelogEntry struct {
	Version          string `json:"version"`
	Date             string `json:"date"`
	GitHubReleaseTag string `json:"githubReleaseTag,omitempty"`
	SecurityFix      bool   `json:"securityFix,omitempty"`
	Breaking         bool   `json:"breaking,omitempty"`
	MaintainerNote   string `json:"maintainerNote,omitempty"`
	UpstreamSummary  string `json:"upstreamSummary,omitempty"`
}

// EnvDefault describes a default KEY=VALUE entry pre-populated into .env.
type EnvDefault struct {
	Key         string `json:"key"`
	Default     string `json:"default"`
	Description string `json:"description"`
	Required    bool   `json:"required,omitempty"`
}

// AutoSecret declares an initial random value generated into .env on first install.
type AutoSecret struct {
	Key         string `json:"key"`
	Description string `json:"description,omitempty"`
}

// StoreAppManifest extends the curated app metadata for the App Store UI.
type StoreAppManifest struct {
	ID                  string          `json:"id"`
	Name                string          `json:"name"`
	Developer           string          `json:"developer,omitempty"`
	Description         string          `json:"description"`
	About               string          `json:"about,omitempty"`
	Category            string          `json:"category"`
	Version             string          `json:"version"`
	Source              string          `json:"source"`
	Maintainers         []string        `json:"maintainers"`
	MinimumAcasaVersion string          `json:"minimumAcasaVersion,omitempty"`
	Web                 WebEndpoint     `json:"web"`
	Ports               []ExtraPort     `json:"ports,omitempty"`
	HealthCheck         HealthCheckSpec `json:"healthCheck"`
	Data                []string        `json:"data"`
	MinimumMemoryMB     int             `json:"minimumMemoryMB"`
	GPU                 string          `json:"gpu"`
	NetworkIdentity     bool            `json:"networkIdentity"`
	EnvDefaults         []EnvDefault    `json:"envDefaults,omitempty"`
	AutoSecrets         []AutoSecret    `json:"autoSecrets,omitempty"`
	Exceptions          []ExceptionSpec `json:"exceptions,omitempty"`
}

// StoreApp is a full catalogue entry including Compose template, SVG icon, and version changelog.
type StoreApp struct {
	App         StoreAppManifest `json:"app"`
	ComposeYAML string           `json:"composeYaml"`
	Changelog   []ChangelogEntry `json:"changelog"`
	IconSVG     string           `json:"iconSvg"`
}

// Manifest returns the manifest.json that servers get for this version.
func (a StoreApp) Manifest() ([]byte, error) {
	s := a.App
	if len(s.AutoSecrets) > 0 || slices.ContainsFunc(s.EnvDefaults, func(e EnvDefault) bool { return e.Required }) {
		return nil, errors.New("secrets and required settings of an app in the store don't reach servers yet")
	}
	return json.Marshal(AppManifest{
		ID: s.ID, Name: s.Name, Description: s.Description, Category: s.Category, Version: s.Version,
		Source: s.Source, Maintainers: s.Maintainers, Web: s.Web, Ports: s.Ports, HealthCheck: s.HealthCheck,
		Data: s.Data, MinimumMemoryMB: s.MinimumMemoryMB, GPU: s.GPU, NetworkIdentity: s.NetworkIdentity, Exceptions: s.Exceptions,
	})
}

// StoreBundle is the compiled bundle produced by `acasa-apps` (`make index`).
type StoreBundle struct {
	Format string     `json:"format"`
	Apps   []StoreApp `json:"apps"`
}

// LoadStarterBundle parses the embedded offline-ready acasa-apps starter bundle.
func LoadStarterBundle() (StoreBundle, error) {
	return ParseStoreBundle(starterBundleJSON)
}

// ParseStoreBundle decodes and validates a compiled acasa-apps JSON bundle.
func ParseStoreBundle(raw []byte) (StoreBundle, error) {
	var bundle StoreBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return StoreBundle{}, fmt.Errorf("parse store bundle: %w", err)
	}
	if bundle.Format != "acasa-catalogue-bundle-v1" {
		return StoreBundle{}, fmt.Errorf("unsupported store bundle format %q", bundle.Format)
	}
	if bundle.Apps == nil {
		bundle.Apps = []StoreApp{}
	}
	for i := range bundle.Apps {
		if bundle.Apps[i].Changelog == nil {
			bundle.Apps[i].Changelog = []ChangelogEntry{}
		}
		if bundle.Apps[i].App.Data == nil {
			bundle.Apps[i].App.Data = []string{}
		}
		if bundle.Apps[i].App.Maintainers == nil {
			bundle.Apps[i].App.Maintainers = []string{}
		}
	}
	slices.SortFunc(bundle.Apps, func(a, b StoreApp) int {
		return strings.Compare(a.App.Name, b.App.Name)
	})
	return bundle, nil
}

// ChangesSince returns all newest-first changelog entries newer than installedVersion
// (stopping before installedVersion if found). This powers multi-version upgrade
// warnings so no breaking maintainer note is ever skipped.
func ChangesSince(changelog []ChangelogEntry, installedVersion string) []ChangelogEntry {
	if installedVersion == "" {
		return slices.Clone(changelog)
	}
	var pending []ChangelogEntry
	for _, entry := range changelog {
		if entry.Version == installedVersion {
			break
		}
		pending = append(pending, entry)
	}
	return pending
}

// HasBreakingChanges reports whether any pending changelog entry requires human action.
func HasBreakingChanges(entries []ChangelogEntry) bool {
	for _, e := range entries {
		if e.Breaking {
			return true
		}
	}
	return false
}
