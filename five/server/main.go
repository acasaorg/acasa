// Throwaway: spike 5. A small API with everything that usually goes wrong in generated clients.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

// Item is something in a folder.
type Item struct {
	Name     string    `json:"name"`
	Size     int64     `json:"size" doc:"Bytes. Can be larger than JavaScript counts exactly"`
	Kind     string    `json:"kind" doc:"file or folder. More may come, treat an unknown one as a file"`
	Modified time.Time `json:"modified"`
	Note     *string   `json:"note,omitempty" doc:"Left out when there is none"`
}

// Folder holds items.
type Folder struct {
	ID       string     `json:"id"`
	Items    []Item     `json:"items" nullable:"false"`
	Tags     []string   `json:"tags" doc:"Go writes null for an unset list"`
	Shared   *time.Time `json:"shared,omitempty"`
	Birthday string     `json:"birthday,omitempty" format:"date"`
}

// Failure is every error. The app shows its own sentence for the code.
type Failure struct {
	Status int               `json:"status"`
	Code   string            `json:"code" example:"folder.not_found"`
	Values map[string]string `json:"values,omitempty"`
}

func (f *Failure) Error() string  { return f.Code }
func (f *Failure) GetStatus() int { return f.Status }

type folderOut struct{ Body Folder }

func main() {
	huma.NewError = func(status int, _ string, _ ...error) huma.StatusError {
		return &Failure{Status: status, Code: "request.invalid"}
	}
	mux := http.NewServeMux()
	config := huma.DefaultConfig("Spike", "v1")
	config.CreateHooks = nil
	config.OpenAPIPath = ""
	huma.DefaultArrayNullable = false
	config.Formats = map[string]huma.Format{"application/json": wireFormat(), "json": wireFormat()}
	config.Servers = []*huma.Server{{URL: "http://127.0.0.1:8088"}}
	api := humago.New(mux, config)
	when := time.Date(2026, 12, 24, 1, 2, 3, 456000000, time.FixedZone("", 7200))

	huma.Register(api, huma.Operation{OperationID: "get-folder", Method: http.MethodGet, Path: "/api/v1/folders/{id}", Errors: []int{404}},
		func(_ context.Context, in *struct {
			ID string `path:"id"`
		}) (*folderOut, error) {
			note := "hello"
			switch in.ID {
			case "full":
				return &folderOut{Folder{ID: "full", Items: []Item{{"a.jpg", 9007199254740993, "file", when, &note}, {"b", 0, "folder", when, nil}}, Tags: []string{"x"}, Shared: &when, Birthday: "2026-12-24"}}, nil
			case "whole":
				return &folderOut{Folder{ID: "whole", Items: []Item{{"w", 1, "file", when.Truncate(time.Second).UTC(), nil}}, Tags: []string{}}}, nil
			case "nano":
				return &folderOut{Folder{ID: "nano", Items: []Item{{"n", 1, "file", when.Add(789123), nil}}, Tags: []string{}}}, nil
			case "empty":
				return &folderOut{Folder{ID: "empty", Items: []Item{}, Tags: nil}}, nil
			}
			return nil, &Failure{Status: 404, Code: "folder.not_found", Values: map[string]string{"id": in.ID}}
		})
	huma.Register(api, huma.Operation{OperationID: "create-folder", Method: http.MethodPost, Path: "/api/v1/folders", DefaultStatus: 201, Errors: []int{409}},
		func(_ context.Context, in *struct {
			Body struct {
				ID     string     `json:"id" minLength:"1"`
				Shared *time.Time `json:"shared,omitempty"`
			}
		}) (*folderOut, error) {
			if in.Body.ID == "full" {
				return nil, &Failure{Status: 409, Code: "folder.exists"}
			}
			return &folderOut{Folder{ID: in.Body.ID, Items: []Item{}, Tags: []string{}, Shared: in.Body.Shared}}, nil
		})

	// What an older app sees from a newer server: one more field, and one more kind.
	newer := func(kind string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"n","color":"red","tags":[],"items":[{"name":"a","size":1,"kind":%q,"modified":"2026-12-24T01:02:03.000Z","starred":true}]}`, kind)
		}
	}
	mux.HandleFunc("GET /api/v1/folders/newer-field", newer("file"))
	mux.HandleFunc("GET /api/v1/folders/newer-kind", newer("link"))

	if len(os.Args) > 1 {
		doc, err := Description(api.OpenAPI())
		if err != nil {
			panic(err)
		}
		_ = os.WriteFile(os.Args[1]+"/fixed31.json", doc, 0o600)
		return
	}
	fmt.Println(http.ListenAndServe("127.0.0.1:8088", mux))
}
