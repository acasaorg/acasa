// Package api registers the HTTP API. It is the only package that imports Huma.
package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/activity"
	"github.com/acasaorg/acasa/internal/appstore"
	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/doctor"
	"github.com/acasaorg/acasa/internal/gateway"
	"github.com/acasaorg/acasa/internal/https"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/live"
	"github.com/acasaorg/acasa/internal/mcp"
	"github.com/acasaorg/acasa/internal/metrics"
	"github.com/acasaorg/acasa/internal/network"
	"github.com/acasaorg/acasa/internal/notifications"
	"github.com/acasaorg/acasa/internal/pairing"
	"github.com/acasaorg/acasa/internal/remoteaccess"
	"github.com/acasaorg/acasa/internal/selfupdate"
	"github.com/acasaorg/acasa/internal/settings"
	"github.com/acasaorg/acasa/internal/storage"
)

// Health says that the program is running.
type Health struct {
	Status  string `json:"status" enum:"ok" doc:"Always ok when the server answers"`
	Version string `json:"version" doc:"Version of the running server"`
}

type healthOutput struct {
	Body Health
}

func newAPI(mux *http.ServeMux) huma.API {
	huma.DefaultArrayNullable = false // wireFormat never writes null for a list
	config := huma.DefaultConfig(brand.Name+" API", "v1")
	config.Info.License = &huma.License{Name: "AGPL-3.0-or-later", Identifier: "AGPL-3.0-or-later"}
	config.OpenAPIPath = ""  // Register serves Description instead
	config.DocsPath = ""     // the built-in page loads scripts from the internet
	config.SchemasPath = ""  // openapi.json already holds every schema
	config.CreateHooks = nil // no "$schema" field in answers
	config.Formats = map[string]huma.Format{"application/json": wireFormat(), "json": wireFormat()}
	return humago.New(mux, config)
}

// Services are the features behind the routes.
type Services struct {
	Accounts           *accounts.Service
	Activity           *activity.Service
	Apps               *gateway.Service
	BackupsStatus      func(context.Context) (BackupStatus, error)
	Doctor             doctor.Config
	HTTPS              func(*http.Request) (https.Posture, https.RequestStatus)
	Jobs               *jobs.Service
	Live               *live.Hub
	MCP                *mcp.Server
	Metrics            *metrics.Service
	Network            func(context.Context) (network.Status, error)
	Disks              func(context.Context) ([]storage.Disk, error)
	Notifications      *notifications.Service
	Pairing            *pairing.Manager
	RemoteAccess       *remoteaccess.Controller
	RemoteAccessStatus func(context.Context) (RemoteAccessStatus, error)
	Settings           *settings.Service
	Specs              func() metrics.Specs
	Store              *appstore.Service
	AppRunner          *appstore.Runner
	Updates            *selfupdate.Service
}

// Register adds every API route to mux and returns the description of them. For
// the description alone, the services can be empty.
func Register(mux *http.ServeMux, services Services) *huma.OpenAPI {
	r := &routes{mux: mux, huma: newAPI(mux), Services: services, checkEvery: checkEvery, writeTimeout: writeTimeout}

	add(r, everybody, huma.Operation{
		OperationID: "get-health",
		Method:      http.MethodGet,
		Path:        "/api/v1/health",
		Summary:     "Check that the server is running",
	}, func(context.Context, *struct{}) (*healthOutput, error) {
		return &healthOutput{Body: Health{Status: "ok", Version: brand.Version()}}, nil
	})
	addAccounts(r)
	addActivity(r)
	addApps(r)
	addDoctor(r)
	addHTTPS(r)
	addJobs(r)
	addMCP(r)
	addMetrics(r)
	addNetwork(r)
	addDisks(r)
	addHomeStatus(r)
	addNotifications(r)
	addPairing(r)
	addRemoteAccessAndSpecs(r)
	addSettings(r)
	addStore(r)
	addUpdates(r)

	r.handle(everybody, "GET /api/openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		description, err := Description(r.huma.OpenAPI())
		if err != nil {
			writeProblem(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(description)
	})
	r.handle(everybody, "/api/", func(w http.ResponseWriter, _ *http.Request) { // never the web page
		writeProblem(w, &Problem{status: http.StatusNotFound, Code: "no_such_request"})
	})
	return r.huma.OpenAPI()
}
