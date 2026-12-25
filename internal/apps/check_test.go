package apps

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

const image = "docker.io/some/app:1.0@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func example() App {
	return App{
		ID: "some-app", Folder: "/srv/apps/some-app", ServerPorts: []uint16{8080, 2222},
		Web: Web{Service: "app", Port: 80, Host: 20000},
	}
}

// manifest is the part of app.yaml that the check needs.
type manifest struct {
	Data []string
	Web  *struct {
		Service string
		Port    uint16
	}
	Ports []struct {
		Service, Protocol string
		Port              uint16
	}
	Exceptions []struct{ Service, Kind string }
}

func (m manifest) app() App {
	app := example()
	app.Data = m.Data
	if m.Web != nil {
		app.Web.Service, app.Web.Port = m.Web.Service, m.Web.Port
	}
	for _, p := range m.Ports {
		app.Ports = append(app.Ports, Port{Service: p.Service, Number: p.Port, Protocol: p.Protocol})
	}
	for _, e := range m.Exceptions {
		app.Exceptions = append(app.Exceptions, Exception{Service: e.Service, Kind: e.Kind})
	}
	return app
}

type testCase struct {
	Name, Refused, Compose string
	App                    manifest
}

func cases(t testing.TB) (all []testCase) {
	t.Helper()
	raw, err := os.ReadFile("testdata/cases.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(raw, &all); err != nil {
		t.Fatal(err)
	}
	for i := range all {
		all[i].Compose = strings.ReplaceAll(all[i].Compose, "IMAGE", image)
	}
	return all
}

func code(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Code
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func TestCases(t *testing.T) {
	t.Setenv("HOME", "/etc") // nothing may come from the environment
	t.Setenv("NOPE", "from the server")
	for _, c := range cases(t) {
		t.Run(c.Name, func(t *testing.T) {
			file, err := Check(t.Context(), []byte(c.Compose), c.App.app())
			if got := code(err); got != c.Refused {
				t.Errorf("got %q, want %q: %v", got, c.Refused, err)
			}
			if err != nil && file != nil {
				t.Error("a refused app has a file")
			}
		})
	}
}

// The first apps of the catalogue, as they are there.
func TestRecipes(t *testing.T) {
	files, err := filepath.Glob("testdata/recipes/*/compose.yaml")
	if err != nil || len(files) < 6 {
		t.Fatalf("%d recipes, %v", len(files), err)
	}
	for _, name := range files {
		t.Run(filepath.Base(filepath.Dir(name)), func(t *testing.T) {
			compose, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(filepath.Dir(name), "app.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			var m manifest
			if err := yaml.Unmarshal(raw, &m); err != nil {
				t.Fatal(err)
			}
			if _, err := Check(t.Context(), compose, m.app()); err != nil {
				t.Error(err)
			}
		})
	}
}
