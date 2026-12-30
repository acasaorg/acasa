package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/apps"
	"github.com/acasaorg/acasa/internal/appstore"
	"github.com/acasaorg/acasa/internal/catalogue"
)

// StoreAppSummary is one card in the App Store grid (catalogue or installed custom app).
type StoreAppSummary struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Developer       string   `json:"developer,omitempty"`
	Description     string   `json:"description"`
	Category        string   `json:"category"`
	Version         string   `json:"version"`
	Source          string   `json:"source" enum:"catalogue,custom"`
	SourceURL       string   `json:"source_url,omitempty"`
	Maintainers     []string `json:"maintainers"`
	IconSVG         string   `json:"icon_svg,omitempty"`
	Installed       bool     `json:"installed"`
	InstalledMode   string   `json:"installed_mode,omitempty" enum:",curated,override,custom"`
	InstalledVer    string   `json:"installed_version,omitempty"`
	AutoUpdate      string   `json:"auto_update,omitempty" enum:",safe,security,manual"`
	UpdateAvailable bool     `json:"update_available"`
	BreakingUpdate  bool     `json:"breaking_update"`
}

// StoreChangelogEntry is one release in an app's version timeline.
type StoreChangelogEntry struct {
	Version          string `json:"version"`
	Date             string `json:"date"`
	GitHubReleaseTag string `json:"github_release_tag,omitempty"`
	SecurityFix      bool   `json:"security_fix"`
	Breaking         bool   `json:"breaking"`
	MaintainerNote   string `json:"maintainer_note,omitempty"`
	UpstreamSummary  string `json:"upstream_summary,omitempty"`
}

// StoreEnvDefault describes a curated default environment variable.
type StoreEnvDefault struct {
	Key         string `json:"key"`
	Default     string `json:"default"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
}

// StorePort describes a non-gateway port declared by a curated app.
type StorePort struct {
	Service  string `json:"service"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
	Purpose  string `json:"purpose"`
}

// StoreException describes an elevated container permission declared by a curated app.
type StoreException struct {
	Service string `json:"service"`
	Kind    string `json:"kind"`
	Reason  string `json:"reason"`
}

// ComposeFileBody is one Compose YAML layer in a stack.
type ComposeFileBody struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// InstalledAppConfig exposes an installed app's config (env and Compose layers
// are populated for admins only).
type InstalledAppConfig struct {
	Mode            string            `json:"mode" enum:"curated,override,custom"`
	Version         string            `json:"version"`
	AutoUpdate      string            `json:"auto_update" enum:"safe,security,manual"`
	EnvText         string            `json:"env_text,omitempty"`
	ComposeFiles    []ComposeFileBody `json:"compose_files"`
	PreviousVersion string            `json:"previous_version,omitempty"`
	HasRollback     bool              `json:"has_rollback"`
	InstalledAt     time.Time         `json:"installed_at"`
	UpdatedAt       time.Time         `json:"updated_at"`
}

// StoreAppDetail is the full App Store detail view including changelog timeline
// and (for admins) live .env + multi-file Compose config.
type StoreAppDetail struct {
	ID                  string                `json:"id"`
	Name                string                `json:"name"`
	Developer           string                `json:"developer,omitempty"`
	Description         string                `json:"description"`
	About               string                `json:"about,omitempty"`
	Category            string                `json:"category"`
	Version             string                `json:"version"`
	Source              string                `json:"source" enum:"catalogue,custom"`
	SourceURL           string                `json:"source_url,omitempty"`
	Maintainers         []string              `json:"maintainers"`
	MinimumAcasaVersion string                `json:"minimum_acasa_version,omitempty"`
	MinimumMemoryMB     int                   `json:"minimum_memory_mb,omitempty"`
	GPU                 string                `json:"gpu,omitempty"`
	DataFolders         []string              `json:"data_folders"`
	Ports               []StorePort           `json:"ports"`
	Exceptions          []StoreException      `json:"exceptions"`
	EnvDefaults         []StoreEnvDefault     `json:"env_defaults"`
	IconSVG             string                `json:"icon_svg,omitempty"`
	ComposeYAML         string                `json:"compose_yaml,omitempty"`
	Changelog           []StoreChangelogEntry `json:"changelog"`
	PendingChanges      []StoreChangelogEntry `json:"pending_changes"`
	BreakingUpdate      bool                  `json:"breaking_update"`
	Installed           *InstalledAppConfig   `json:"installed,omitempty"`
}

// CapabilityWarningBody flags one security-relevant capability requested by a Compose stack.
type CapabilityWarningBody struct {
	Service string `json:"service"`
	Kind    string `json:"kind"`
	Detail  string `json:"detail"`
}

// CapabilityReportBody summarizes merged services, images, and warnings.
type CapabilityReportBody struct {
	Services []string                `json:"services"`
	Images   []string                `json:"images"`
	Warnings []CapabilityWarningBody `json:"warnings"`
}

// InstallStoreAppBody configures installing a curated catalogue app.
type InstallStoreAppBody struct {
	EnvText      string            `json:"env_text,omitempty"`
	ComposeFiles []ComposeFileBody `json:"compose_files,omitempty"`
	AutoUpdate   string            `json:"auto_update,omitempty" enum:",safe,security,manual"`
}

// CreateCustomAppBody installs a standalone custom multi-file Compose app.
type CreateCustomAppBody struct {
	ID                  string            `json:"id" minLength:"1" maxLength:"48"`
	Name                string            `json:"name,omitempty" maxLength:"64"`
	EnvText             string            `json:"env_text,omitempty"`
	ComposeFiles        []ComposeFileBody `json:"compose_files"`
	AutoUpdate          string            `json:"auto_update,omitempty" enum:",safe,security,manual"`
	GitHubRepo          string            `json:"github_repo,omitempty" maxLength:"256"`
	ConfirmCapabilities bool              `json:"confirm_capabilities,omitempty"`
}

// SaveAppConfigBody updates an installed app's .env, Compose layers, and update policy.
type SaveAppConfigBody struct {
	EnvText             string            `json:"env_text"`
	ComposeFiles        []ComposeFileBody `json:"compose_files,omitempty"`
	AutoUpdate          string            `json:"auto_update,omitempty" enum:",safe,security,manual"`
	ConfirmCapabilities bool              `json:"confirm_capabilities,omitempty"`
	ResetToCurated      bool              `json:"reset_to_curated,omitempty"`
}

// InspectAppComposeBody previews merged services and capability warnings.
type InspectAppComposeBody struct {
	EnvText      string            `json:"env_text,omitempty"`
	ComposeFiles []ComposeFileBody `json:"compose_files"`
}

// ExportAppConfigsBody is a portable archive of all installed app configs.
type ExportAppConfigsBody struct {
	Format     string                 `json:"format"`
	ExportedAt time.Time              `json:"exported_at"`
	Apps       []ExportedAppStackBody `json:"apps"`
}

// ExportedAppStackBody is one app inside a portable config export/import bundle.
type ExportedAppStackBody struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Source       string            `json:"source"`
	Mode         string            `json:"mode"`
	Version      string            `json:"version"`
	AutoUpdate   string            `json:"auto_update"`
	EnvText      string            `json:"env_text"`
	ComposeFiles []ComposeFileBody `json:"compose_files"`
	GitHubRepo   string            `json:"github_repo,omitempty"`
}

// ImportAppConfigsBody imports a previously exported stack bundle.
type ImportAppConfigsBody struct {
	Bundle              ExportAppConfigsBody `json:"bundle"`
	ConfirmCapabilities bool                 `json:"confirm_capabilities,omitempty"`
}

func addStore(r *routes) {
	s := r.Store

	add(r, signedIn, huma.Operation{
		OperationID: "list-store-apps",
		Method:      http.MethodGet,
		Path:        "/api/v1/store/apps",
		Summary:     "List curated catalogue apps and installed custom apps",
	}, func(ctx context.Context, _ *none) (*struct {
		Body struct {
			Apps []StoreAppSummary `json:"apps"`
		}
	}, error,
	) {
		if s == nil {
			return &struct {
				Body struct {
					Apps []StoreAppSummary `json:"apps"`
				}
			}{
				Body: struct {
					Apps []StoreAppSummary `json:"apps"`
				}{Apps: []StoreAppSummary{}},
			}, nil
		}
		installedList, err := s.ListInstalled(ctx)
		if err != nil {
			return nil, err
		}
		installedByID := make(map[string]appstore.InstalledStack, len(installedList))
		for _, inst := range installedList {
			installedByID[inst.ID] = inst
		}

		catApps := s.CatalogueApps()
		out := make([]StoreAppSummary, 0, len(catApps)+len(installedList))
		seen := make(map[string]bool, len(catApps))
		for _, a := range catApps {
			seen[a.App.ID] = true
			sum := StoreAppSummary{
				ID:          a.App.ID,
				Name:        a.App.Name,
				Developer:   a.App.Developer,
				Description: a.App.Description,
				Category:    a.App.Category,
				Version:     a.App.Version,
				Source:      appstore.SourceCatalogue,
				SourceURL:   a.App.Source,
				Maintainers: a.App.Maintainers,
				IconSVG:     a.IconSVG,
			}
			if inst, ok := installedByID[a.App.ID]; ok {
				sum.Installed = true
				sum.InstalledMode = inst.Mode
				sum.InstalledVer = inst.Version
				sum.AutoUpdate = inst.AutoUpdate
				if inst.Version != a.App.Version {
					sum.UpdateAvailable = true
					sum.BreakingUpdate = catalogue.HasBreakingChanges(catalogue.ChangesSince(a.Changelog, inst.Version))
				}
			}
			out = append(out, sum)
		}
		for _, inst := range installedList {
			if seen[inst.ID] {
				continue
			}
			out = append(out, StoreAppSummary{
				ID:            inst.ID,
				Name:          inst.Name,
				Description:   "Custom Docker Compose app",
				Category:      "tools",
				Version:       inst.Version,
				Source:        appstore.SourceCustom,
				SourceURL:     inst.GitHubRepo,
				Maintainers:   []string{},
				Installed:     true,
				InstalledMode: inst.Mode,
				InstalledVer:  inst.Version,
				AutoUpdate:    inst.AutoUpdate,
			})
		}
		return &struct {
			Body struct {
				Apps []StoreAppSummary `json:"apps"`
			}
		}{
			Body: struct {
				Apps []StoreAppSummary `json:"apps"`
			}{Apps: out},
		}, nil
	})

	add(r, signedIn, huma.Operation{
		OperationID: "get-store-app",
		Method:      http.MethodGet,
		Path:        "/api/v1/store/apps/{id}",
		Summary:     "Read full App Store detail, version changelog timeline, and admin config",
	}, func(ctx context.Context, in *idInput) (*struct{ Body StoreAppDetail }, error) {
		if s == nil {
			return nil, appstore.ErrNotFound
		}
		isAdmin := callerOf(ctx).session.Account.Role == accounts.Admin
		inst, instErr := s.GetInstalled(ctx, in.ID)
		hasInst := instErr == nil
		if instErr != nil && !errors.Is(instErr, appstore.ErrNotFound) {
			return nil, instErr
		}
		cat, hasCat := s.CatalogueApp(in.ID)
		if !hasCat && !hasInst {
			return nil, appstore.ErrNotFound
		}

		detail := StoreAppDetail{
			ID:             in.ID,
			Maintainers:    []string{},
			DataFolders:    []string{},
			Ports:          []StorePort{},
			Exceptions:     []StoreException{},
			EnvDefaults:    []StoreEnvDefault{},
			Changelog:      []StoreChangelogEntry{},
			PendingChanges: []StoreChangelogEntry{},
		}
		if hasCat {
			detail.Name = cat.App.Name
			detail.Developer = cat.App.Developer
			detail.Description = cat.App.Description
			detail.About = cat.App.About
			detail.Category = cat.App.Category
			detail.Version = cat.App.Version
			detail.Source = appstore.SourceCatalogue
			detail.SourceURL = cat.App.Source
			detail.Maintainers = cat.App.Maintainers
			detail.MinimumAcasaVersion = cat.App.MinimumAcasaVersion
			detail.MinimumMemoryMB = cat.App.MinimumMemoryMB
			detail.GPU = cat.App.GPU
			detail.DataFolders = cat.App.Data
			detail.IconSVG = cat.IconSVG
			detail.ComposeYAML = cat.ComposeYAML
			for _, p := range cat.App.Ports {
				detail.Ports = append(detail.Ports, StorePort{
					Service: p.Service, Port: p.Port, Protocol: p.Protocol, Purpose: p.Purpose,
				})
			}
			for _, e := range cat.App.Exceptions {
				detail.Exceptions = append(detail.Exceptions, StoreException{
					Service: e.Service, Kind: e.Kind, Reason: e.Reason,
				})
			}
			for _, d := range cat.App.EnvDefaults {
				detail.EnvDefaults = append(detail.EnvDefaults, StoreEnvDefault{
					Key: d.Key, Default: d.Default, Description: d.Description, Required: d.Required,
				})
			}
			detail.Changelog = toChangelogEntries(cat.Changelog)
		} else {
			detail.Name = inst.Name
			detail.Description = "Custom Docker Compose app"
			detail.Category = "tools"
			detail.Version = inst.Version
			detail.Source = appstore.SourceCustom
			detail.SourceURL = inst.GitHubRepo
		}

		if hasInst {
			cfg := &InstalledAppConfig{
				Mode:            inst.Mode,
				Version:         inst.Version,
				AutoUpdate:      inst.AutoUpdate,
				ComposeFiles:    []ComposeFileBody{},
				PreviousVersion: inst.PreviousVersion,
				HasRollback:     inst.HasRollback,
				InstalledAt:     inst.InstalledAt,
				UpdatedAt:       inst.UpdatedAt,
			}
			// Only admins may read .env and Compose files.
			if isAdmin {
				cfg.EnvText = inst.EnvText
				cfg.ComposeFiles = toComposeFileBodies(inst.ComposeFiles)
			}
			detail.Installed = cfg
			if hasCat && inst.Version != cat.App.Version {
				pending := catalogue.ChangesSince(cat.Changelog, inst.Version)
				detail.PendingChanges = toChangelogEntries(pending)
				detail.BreakingUpdate = catalogue.HasBreakingChanges(pending)
			}
		}
		return &struct{ Body StoreAppDetail }{Body: detail}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "install-store-app",
		Method:      http.MethodPost,
		Path:        "/api/v1/store/apps/{id}/install",
		Summary:     "Install an app from the curated catalogue",
	}, func(ctx context.Context, in *struct {
		ID   string `path:"id" maxLength:"64"`
		Body InstallStoreAppBody
	},
	) (*struct{ Body InstalledAppConfig }, error) {
		if s == nil {
			return nil, appstore.ErrNotFound
		}
		inst, err := s.InstallFromCatalogue(ctx, in.ID, appstore.InstallInput{
			EnvText:      in.Body.EnvText,
			ComposeFiles: fromComposeFileBodies(in.Body.ComposeFiles),
			AutoUpdate:   in.Body.AutoUpdate,
		})
		if err != nil {
			return nil, err
		}
		return &struct{ Body InstalledAppConfig }{Body: toInstalledConfig(inst)}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "create-custom-app",
		Method:      http.MethodPost,
		Path:        "/api/v1/store/custom",
		Summary:     "Install a standalone custom multi-file Docker Compose app",
	}, func(ctx context.Context, in *struct{ Body CreateCustomAppBody }) (*struct {
		Body struct {
			Installed    InstalledAppConfig   `json:"installed"`
			Capabilities CapabilityReportBody `json:"capabilities"`
		}
	}, error,
	) {
		if s == nil {
			return nil, appstore.ErrNotFound
		}
		inst, report, err := s.CreateCustomApp(ctx, appstore.CustomAppInput{
			ID:                  in.Body.ID,
			Name:                in.Body.Name,
			EnvText:             in.Body.EnvText,
			ComposeFiles:        fromComposeFileBodies(in.Body.ComposeFiles),
			AutoUpdate:          in.Body.AutoUpdate,
			GitHubRepo:          in.Body.GitHubRepo,
			ConfirmCapabilities: in.Body.ConfirmCapabilities,
		})
		if err != nil {
			return nil, err
		}
		return &struct {
			Body struct {
				Installed    InstalledAppConfig   `json:"installed"`
				Capabilities CapabilityReportBody `json:"capabilities"`
			}
		}{
			Body: struct {
				Installed    InstalledAppConfig   `json:"installed"`
				Capabilities CapabilityReportBody `json:"capabilities"`
			}{
				Installed:    toInstalledConfig(inst),
				Capabilities: toCapabilityReport(report),
			},
		}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "inspect-app-compose",
		Method:      http.MethodPost,
		Path:        "/api/v1/store/apps/{id}/inspect",
		Summary:     "Validate multi-file Compose and .env and return a Capability Diff",
	}, func(ctx context.Context, in *struct {
		ID   string `path:"id" maxLength:"64"`
		Body InspectAppComposeBody
	},
	) (*struct{ Body CapabilityReportBody }, error) {
		if s == nil {
			return nil, appstore.ErrNotFound
		}
		report, err := s.InspectCompose(ctx, in.ID, fromComposeFileBodies(in.Body.ComposeFiles), in.Body.EnvText)
		if err != nil {
			return nil, err
		}
		return &struct{ Body CapabilityReportBody }{Body: toCapabilityReport(report)}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "save-app-config",
		Method:      http.MethodPut,
		Path:        "/api/v1/store/apps/{id}/config",
		Summary:     "Save an installed app's .env, Compose layers, and auto-update policy",
	}, func(ctx context.Context, in *struct {
		ID   string `path:"id" maxLength:"64"`
		Body SaveAppConfigBody
	}) (*struct {
		Body struct {
			Installed    InstalledAppConfig   `json:"installed"`
			Capabilities CapabilityReportBody `json:"capabilities"`
		}
	}, error,
	) {
		if s == nil {
			return nil, appstore.ErrNotFound
		}
		inst, report, err := s.SaveConfig(ctx, in.ID, appstore.ConfigInput{
			EnvText:             in.Body.EnvText,
			ComposeFiles:        fromComposeFileBodies(in.Body.ComposeFiles),
			AutoUpdate:          in.Body.AutoUpdate,
			ConfirmCapabilities: in.Body.ConfirmCapabilities,
			ResetToCurated:      in.Body.ResetToCurated,
		})
		if err != nil {
			return nil, err
		}
		return &struct {
			Body struct {
				Installed    InstalledAppConfig   `json:"installed"`
				Capabilities CapabilityReportBody `json:"capabilities"`
			}
		}{
			Body: struct {
				Installed    InstalledAppConfig   `json:"installed"`
				Capabilities CapabilityReportBody `json:"capabilities"`
			}{
				Installed:    toInstalledConfig(inst),
				Capabilities: toCapabilityReport(report),
			},
		}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "rollback-app",
		Method:      http.MethodPost,
		Path:        "/api/v1/store/apps/{id}/rollback",
		Summary:     "Roll an installed app back to its previous .env, Compose, and version",
	}, func(ctx context.Context, in *idInput) (*struct{ Body InstalledAppConfig }, error) {
		if s == nil {
			return nil, appstore.ErrNotFound
		}
		inst, err := s.Rollback(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		return &struct{ Body InstalledAppConfig }{Body: toInstalledConfig(inst)}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "uninstall-app",
		Method:      http.MethodDelete,
		Path:        "/api/v1/store/apps/{id}",
		Summary:     "Uninstall an app stack",
	}, func(ctx context.Context, in *idInput) (*none, error) {
		if s == nil {
			return nil, appstore.ErrNotFound
		}
		return nil, s.Uninstall(ctx, in.ID)
	})

	add(r, admins, huma.Operation{
		OperationID: "export-app-configs",
		Method:      http.MethodGet,
		Path:        "/api/v1/store/export",
		Summary:     "Export a portable bundle of every installed app's .env and Compose files",
	}, func(ctx context.Context, _ *none) (*struct{ Body ExportAppConfigsBody }, error) {
		if s == nil {
			return nil, appstore.ErrNotFound
		}
		bundle, err := s.ExportConfigs(ctx)
		if err != nil {
			return nil, err
		}
		items := make([]ExportedAppStackBody, len(bundle.Apps))
		for i, a := range bundle.Apps {
			items[i] = ExportedAppStackBody{
				ID:           a.ID,
				Name:         a.Name,
				Source:       a.Source,
				Mode:         a.Mode,
				Version:      a.Version,
				AutoUpdate:   a.AutoUpdate,
				EnvText:      a.EnvText,
				ComposeFiles: toComposeFileBodies(a.ComposeFiles),
				GitHubRepo:   a.GitHubRepo,
			}
		}
		return &struct{ Body ExportAppConfigsBody }{
			Body: ExportAppConfigsBody{
				Format:     bundle.Format,
				ExportedAt: bundle.ExportedAt,
				Apps:       items,
			},
		}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "import-app-configs",
		Method:      http.MethodPost,
		Path:        "/api/v1/store/import",
		Summary:     "Import an exported app configs bundle (.env and Compose files)",
	}, func(ctx context.Context, in *struct{ Body ImportAppConfigsBody }) (*struct {
		Body struct {
			Imported int `json:"imported"`
		}
	}, error,
	) {
		if s == nil {
			return nil, appstore.ErrNotFound
		}
		stacks := make([]appstore.InstalledStack, len(in.Body.Bundle.Apps))
		for i, a := range in.Body.Bundle.Apps {
			stacks[i] = appstore.InstalledStack{
				ID:           a.ID,
				Name:         a.Name,
				Source:       a.Source,
				Mode:         a.Mode,
				Version:      a.Version,
				AutoUpdate:   a.AutoUpdate,
				EnvText:      a.EnvText,
				ComposeFiles: fromComposeFileBodies(a.ComposeFiles),
				GitHubRepo:   a.GitHubRepo,
			}
		}
		count, err := s.ImportConfigs(ctx, appstore.ExportBundle{
			Format:     in.Body.Bundle.Format,
			ExportedAt: in.Body.Bundle.ExportedAt,
			Apps:       stacks,
		}, in.Body.ConfirmCapabilities)
		if err != nil {
			return nil, err
		}
		return &struct {
			Body struct {
				Imported int `json:"imported"`
			}
		}{
			Body: struct {
				Imported int `json:"imported"`
			}{Imported: count},
		}, nil
	})
}

func toChangelogEntries(in []catalogue.ChangelogEntry) []StoreChangelogEntry {
	out := make([]StoreChangelogEntry, len(in))
	for i, c := range in {
		out[i] = StoreChangelogEntry{
			Version:          c.Version,
			Date:             c.Date,
			GitHubReleaseTag: c.GitHubReleaseTag,
			SecurityFix:      c.SecurityFix,
			Breaking:         c.Breaking,
			MaintainerNote:   c.MaintainerNote,
			UpstreamSummary:  c.UpstreamSummary,
		}
	}
	return out
}

func toComposeFileBodies(in []apps.ComposeFile) []ComposeFileBody {
	out := make([]ComposeFileBody, len(in))
	for i, f := range in {
		out[i] = ComposeFileBody{Name: f.Name, Content: f.Content}
	}
	return out
}

func fromComposeFileBodies(in []ComposeFileBody) []apps.ComposeFile {
	out := make([]apps.ComposeFile, len(in))
	for i, f := range in {
		out[i] = apps.ComposeFile{Name: f.Name, Content: f.Content}
	}
	return out
}

func toInstalledConfig(inst appstore.InstalledStack) InstalledAppConfig {
	return InstalledAppConfig{
		Mode:            inst.Mode,
		Version:         inst.Version,
		AutoUpdate:      inst.AutoUpdate,
		EnvText:         inst.EnvText,
		ComposeFiles:    toComposeFileBodies(inst.ComposeFiles),
		PreviousVersion: inst.PreviousVersion,
		HasRollback:     inst.HasRollback,
		InstalledAt:     inst.InstalledAt,
		UpdatedAt:       inst.UpdatedAt,
	}
}

func toCapabilityReport(r apps.CapabilityReport) CapabilityReportBody {
	warnings := make([]CapabilityWarningBody, len(r.Warnings))
	for i, w := range r.Warnings {
		warnings[i] = CapabilityWarningBody{Service: w.Service, Kind: w.Kind, Detail: w.Detail}
	}
	return CapabilityReportBody{
		Services: r.Services,
		Images:   r.Images,
		Warnings: warnings,
	}
}
