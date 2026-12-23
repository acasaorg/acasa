// Package api registers the HTTP API. It is the only package that imports Huma.
package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/acasaorg/acasa/internal/brand"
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
	config.Info.License = &huma.License{Name: "Apache-2.0", Identifier: "Apache-2.0"}
	config.OpenAPIPath = ""  // Register serves Description instead
	config.DocsPath = ""     // the built-in page loads scripts from the internet
	config.SchemasPath = ""  // openapi.json already holds every schema
	config.CreateHooks = nil // no "$schema" field in answers
	config.Formats = map[string]huma.Format{"application/json": wireFormat(), "json": wireFormat()}
	return humago.New(mux, config)
}

// Register adds every API route to mux and returns the description of them.
func Register(mux *http.ServeMux) *huma.OpenAPI {
	a := newAPI(mux)

	huma.Register(a, huma.Operation{
		OperationID: "get-health",
		Method:      http.MethodGet,
		Path:        "/api/v1/health",
		Summary:     "Check that the server is running",
	}, func(context.Context, *struct{}) (*healthOutput, error) {
		return &healthOutput{Body: Health{Status: "ok", Version: brand.Version()}}, nil
	})

	mux.HandleFunc("GET /api/openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		description, err := Description(a.OpenAPI())
		if err != nil {
			http.Error(w, "", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(description)
	})
	return a.OpenAPI()
}
