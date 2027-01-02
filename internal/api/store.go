package api

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"golang.org/x/mod/semver"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/apps"
	"github.com/acasaorg/acasa/internal/appstore"
	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/jobs"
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
	UpdateAvailable bool     `json:"update_available" doc:"It can be updated now, for admins"`
	BreakingUpdate  bool     `json:"breaking_update"`
	State           string   `json:"state" doc:"not_installed, removed when its data is kept, unfinished, running, stopped, updating, update_stuck when not even the old version starts, restoring while it comes back from a backup, damaged, docker_unavailable, or unknown. Treat another value like unknown"`
	CanInstall      bool     `json:"can_install" doc:"It can be installed now"`
	Job             *Job     `json:"job,omitempty" doc:"The newest job of this app, for admins"`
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
	UpdateVersion       string                `json:"update_version,omitempty" doc:"To this version it can be updated now, for admins"`
	LastUpdate          *StoreAppUpdate       `json:"last_update,omitempty" doc:"How its last update ended, for admins"`
	Installed           *InstalledAppConfig   `json:"installed,omitempty"`
	State               string                `json:"state" doc:"not_installed, removed when its data is kept, unfinished, running, stopped, updating, update_stuck when not even the old version starts, restoring while it comes back from a backup, damaged, docker_unavailable, or unknown. Treat another value like unknown"`
	CanInstall          bool                  `json:"can_install" doc:"It can be installed now"`
	Job                 *Job                  `json:"job,omitempty" doc:"The newest job of this app, for admins"`
	Offers              string                `json:"offers" doc:"Why can_install may be false: not_yet when this version of acasa can't install apps, loading, ready, unreachable, untrusted or expired"`
}

// StoreAppUpdate is an update that has ended.
type StoreAppUpdate struct {
	From    string    `json:"from"`
	To      string    `json:"to"`
	EndedAt time.Time `json:"ended_at"`
	Worked  bool      `json:"worked" doc:"Else the old version is back"`
	Reason  string    `json:"reason,omitempty" doc:"Why it didn't work, as the code of an error"`
}

// StoreApps is the whole store.
type StoreApps struct {
	Apps   []StoreAppSummary `json:"apps"`
	Offers string            `json:"offers" doc:"The same as in the detail of an app"`
}

// StartAppJobBody says what to do with an app.
type StartAppJobBody struct {
	Action string `json:"action" enum:"install,start,stop,remove,update" doc:"remove keeps the data of the app. update goes back by itself when the new version doesn't work"`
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
		Summary:     "List the apps of the catalogue and everything that is installed. A member gets only the apps that they may open",
	}, func(ctx context.Context, _ *none) (*struct{ Body StoreApps }, error) {
		now, err := r.appsNow(ctx)
		if err != nil {
			return nil, err
		}
		out := StoreApps{Apps: []StoreAppSummary{}, Offers: string(now.offers)}
		for _, a := range s.CatalogueApps() {
			if !now.shows(a.App.ID) {
				continue
			}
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
			now.describe(a.App.ID, &sum)
			to, news := now.update(a)
			sum.UpdateAvailable, sum.BreakingUpdate = to != "", breaks(news)
			out.Apps = append(out.Apps, sum)
		}
		for _, id := range slices.Sorted(maps.Keys(now.apps)) {
			if _, ok := s.CatalogueApp(id); ok || !now.shows(id) {
				continue
			}
			sum := StoreAppSummary{ID: id, Name: id, Category: "tools", Version: now.apps[id].Version, Source: appstore.SourceCatalogue, Maintainers: []string{}}
			now.describe(id, &sum)
			out.Apps = append(out.Apps, sum)
		}
		return &struct{ Body StoreApps }{out}, nil
	})

	add(r, signedIn, huma.Operation{
		OperationID: "get-store-app",
		Method:      http.MethodGet,
		Path:        "/api/v1/store/apps/{id}",
		Summary:     "Read full App Store detail, version changelog timeline, and admin config",
	}, func(ctx context.Context, in *idInput) (*struct{ Body StoreAppDetail }, error) {
		now, err := r.appsNow(ctx)
		if err != nil {
			return nil, err
		}
		inst := now.apps[in.ID]
		hasInst := inst.Installed()
		_, isHere := now.apps[in.ID] // perhaps only its data
		cat, hasCat := s.CatalogueApp(in.ID)
		if !hasCat && !isHere || !now.shows(in.ID) {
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
			to, news := now.update(cat)
			detail.UpdateVersion, detail.PendingChanges, detail.BreakingUpdate = to, toChangelogEntries(news), breaks(news)
		} else {
			detail.Name = in.ID
			detail.Category = "tools"
			detail.Version = inst.Version
			detail.Source = appstore.SourceCatalogue
		}
		var sum StoreAppSummary
		now.describe(in.ID, &sum)
		detail.State, detail.CanInstall, detail.Job, detail.Offers = sum.State, sum.CanInstall, sum.Job, string(now.offers)

		if last := inst.LastUpdate; now.mine == nil && last != nil && !last.Ended.IsZero() {
			detail.LastUpdate = &StoreAppUpdate{From: last.From, To: last.To, EndedAt: last.Ended, Worked: last.Worked, Reason: last.Reason}
		}
		if hasInst {
			detail.Installed = &InstalledAppConfig{
				Mode: appstore.ModeCurated, Version: inst.Version, AutoUpdate: appstore.AutoUpdateManual,
				ComposeFiles: []ComposeFileBody{}, InstalledAt: inst.InstalledAt, UpdatedAt: inst.InstalledAt,
			}
		}
		return &struct{ Body StoreAppDetail }{Body: detail}, nil
	})

	add(r, admins, huma.Operation{
		OperationID:   "start-app-job",
		Method:        http.MethodPost,
		Path:          "/api/v1/store/apps/{id}/jobs",
		Summary:       "Install, start, stop, remove or update an app",
		Description:   "Answers at once with the job that does it. Its end comes as an event.",
		DefaultStatus: http.StatusAccepted,
	}, func(ctx context.Context, in *struct {
		ID   string `path:"id" maxLength:"64"`
		Body StartAppJobBody
	},
	) (*struct{ Body Job }, error) {
		kind := map[string]string{
			"install": appstore.JobInstall, "start": appstore.JobStart, "stop": appstore.JobStop, "remove": appstore.JobRemove, "update": appstore.JobUpdate,
		}[in.Body.Action]
		job, err := r.AppRunner.Do(ctx, kind, in.ID, callerOf(ctx).session.Account.ID)
		if err != nil {
			return nil, err
		}
		return &struct{ Body Job }{toJob(job)}, nil
	})

	add(r, admins, huma.Operation{
		OperationID:   "delete-app",
		Method:        http.MethodPost,
		Path:          "/api/v1/store/apps/{id}/delete",
		Summary:       "Delete an app with all its data, with the password of the admin",
		Description:   "Answers at once with the job that does it. The data can't come back.",
		DefaultStatus: http.StatusAccepted,
	}, func(ctx context.Context, in *struct {
		ID   string `path:"id" maxLength:"64"`
		Body struct {
			Password string `json:"password" maxLength:"1024" doc:"Of the admin who asks"`
		}
	},
	) (*struct{ Body Job }, error) {
		c := callerOf(ctx)
		job, err := r.AppRunner.Delete(ctx, in.ID, c.session.Account.ID, func(plan *hostdv1.MakePlanRequest) error {
			return r.Accounts.Prove(ctx, c.session, c.address, in.Body.Password, plan)
		})
		if err != nil {
			return nil, err
		}
		return &struct{ Body Job }{toJob(job)}, nil
	})

	// What changes a setup that nothing uses yet. The routes stay for v1.1.
	add(r, admins, huma.Operation{
		OperationID: "install-store-app",
		Method:      http.MethodPost,
		Path:        "/api/v1/store/apps/{id}/install",
		Deprecated:  true,
		Summary:     "Install an app from the curated catalogue",
	}, func(_ context.Context, _ *struct {
		ID   string `path:"id" maxLength:"64"`
		Body InstallStoreAppBody
	},
	) (*struct{ Body InstalledAppConfig }, error) {
		return nil, appstore.ErrSetupUnavailable
	})

	add(r, admins, huma.Operation{
		OperationID: "create-custom-app",
		Method:      http.MethodPost,
		Path:        "/api/v1/store/custom",
		Deprecated:  true,
		Summary:     "Install a standalone custom multi-file Docker Compose app",
	}, func(_ context.Context, _ *struct{ Body CreateCustomAppBody }) (*struct {
		Body struct {
			Installed    InstalledAppConfig   `json:"installed"`
			Capabilities CapabilityReportBody `json:"capabilities"`
		}
	}, error,
	) {
		return nil, appstore.ErrSetupUnavailable
	})

	add(r, admins, huma.Operation{
		OperationID: "inspect-app-compose",
		Method:      http.MethodPost,
		Path:        "/api/v1/store/apps/{id}/inspect",
		Deprecated:  true,
		Summary:     "Validate multi-file Compose and .env and return a Capability Diff",
	}, func(_ context.Context, _ *struct {
		ID   string `path:"id" maxLength:"64"`
		Body InspectAppComposeBody
	},
	) (*struct{ Body CapabilityReportBody }, error) {
		return nil, appstore.ErrSetupUnavailable
	})

	add(r, admins, huma.Operation{
		OperationID: "save-app-config",
		Method:      http.MethodPut,
		Path:        "/api/v1/store/apps/{id}/config",
		Deprecated:  true,
		Summary:     "Save an installed app's .env, Compose layers, and auto-update policy",
	}, func(_ context.Context, _ *struct {
		ID   string `path:"id" maxLength:"64"`
		Body SaveAppConfigBody
	}) (*struct {
		Body struct {
			Installed    InstalledAppConfig   `json:"installed"`
			Capabilities CapabilityReportBody `json:"capabilities"`
		}
	}, error,
	) {
		return nil, appstore.ErrSetupUnavailable
	})

	add(r, admins, huma.Operation{
		OperationID: "rollback-app",
		Method:      http.MethodPost,
		Path:        "/api/v1/store/apps/{id}/rollback",
		Deprecated:  true,
		Summary:     "Roll an installed app back to its previous .env, Compose, and version",
	}, func(_ context.Context, _ *idInput) (*struct{ Body InstalledAppConfig }, error) {
		return nil, appstore.ErrSetupUnavailable
	})

	add(r, admins, huma.Operation{
		OperationID: "uninstall-app",
		Method:      http.MethodDelete,
		Path:        "/api/v1/store/apps/{id}",
		Deprecated:  true,
		Summary:     "Uninstall an app stack",
	}, func(_ context.Context, _ *idInput) (*none, error) {
		return nil, appstore.ErrSetupUnavailable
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
		Deprecated:  true,
		Summary:     "Import an exported app configs bundle (.env and Compose files)",
	}, func(_ context.Context, _ *struct{ Body ImportAppConfigsBody }) (*struct {
		Body struct {
			Imported int `json:"imported"`
		}
	}, error,
	) {
		return nil, appstore.ErrSetupUnavailable
	})
}

// appsNow is how all apps are in this moment.
type appsNow struct {
	apps    map[string]appstore.App
	known   bool // acasa-hostd answered
	offered map[string]string
	offers  appstore.Offers
	jobs    map[string]jobs.Job // only for admins
	mine    map[string]bool     // what a member may open, and nil for an admin
}

// shows says whether this person may know of an app.
func (now appsNow) shows(id string) bool { return now.mine == nil || now.mine[id] }

func (r *routes) appsNow(ctx context.Context) (appsNow, error) {
	var now appsNow
	admin := callerOf(ctx).session.Account.Role == accounts.Admin
	var wait time.Duration
	if admin { // nobody else can install something
		wait = 300 * time.Millisecond // the home page waits for this too
	}
	var err error
	if admin {
		if now.jobs, err = r.AppRunner.Jobs(ctx); err != nil {
			return now, err
		}
	}
	if !admin {
		list, err := r.Apps.List(ctx, callerOf(ctx).session.Account)
		if err != nil {
			return now, err
		}
		now.mine = make(map[string]bool, len(list))
		for _, app := range list {
			now.mine[app.ID] = true
		}
	}
	now.offered, now.offers = r.AppRunner.Offered(ctx, wait)
	// The newest, after everything that may take time.
	if now.apps, err = r.AppRunner.Apps(ctx); err != nil {
		slog.Warn("acasa-hostd doesn't say how the apps are", "error", err)
	}
	now.known = err == nil
	return now, nil
}

// describe adds to an app of the store what is true on this server.
func (now appsNow) describe(id string, to *StoreAppSummary) {
	app, ok := now.apps[id]
	switch {
	case ok:
		to.State = string(app.State)
	case now.known:
		to.State = string(appstore.StateNotInstalled)
	default:
		to.State = string(appstore.StateUnknown)
	}
	if app.Installed() {
		to.Installed, to.InstalledMode, to.InstalledVer, to.AutoUpdate = true, appstore.ModeCurated, app.Version, appstore.AutoUpdateManual
	}
	_, offered := now.offered[id]
	// The files of an app that was healthy once are still here.
	to.CanInstall = now.known && !to.Installed && app.State != appstore.StateDamaged && (offered || app.EverFinished)
	if job, ok := now.jobs[id]; ok {
		out := toJob(job)
		to.Job = &out
	}
}

// update returns the version to which an app can be updated now, and what is new.
func (now appsNow) update(app catalogue.StoreApp) (to string, news []catalogue.ChangelogEntry) {
	here := now.apps[app.App.ID]
	// Nobody could keep people out of other ports during the check.
	if now.mine != nil || len(app.App.Ports) > 0 {
		return "", nil
	}
	if to = here.UpdateTo(now.offered[app.App.ID]); to == "" {
		return "", nil
	}
	for _, entry := range app.Changelog {
		if semver.Compare("v"+entry.Version, "v"+here.Version) > 0 && semver.Compare("v"+entry.Version, "v"+to) <= 0 {
			news = append(news, entry)
		}
	}
	return to, news
}

func breaks(news []catalogue.ChangelogEntry) bool {
	return slices.ContainsFunc(news, func(entry catalogue.ChangelogEntry) bool { return entry.Breaking })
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
