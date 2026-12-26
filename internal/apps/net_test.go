package apps

import (
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"
	"go.yaml.in/yaml/v4"
)

// Some rules lie behind another one, so a bad file never reaches them today. They
// are for a later compose-go that reads something in another way. These tests call
// them directly, so that they can't stop working unnoticed.

func TestWriteLooksAtTheFieldsAgain(t *testing.T) {
	project := func(change func(*types.ServiceConfig)) *types.Project {
		s := types.ServiceConfig{Name: "app", Image: image}
		change(&s)
		return &types.Project{Name: "some-app", Services: types.Services{"app": s}}
	}
	if _, err := write(t.Context(), project(func(s *types.ServiceConfig) { s.Pid = "host" }), "some-app"); code(err) != "field" {
		t.Errorf("a field that isn't in the list: %v", err)
	}
	if _, err := write(t.Context(), project(func(s *types.ServiceConfig) { s.Image = "" }), "some-app"); code(err) != "meaning" {
		t.Errorf("a file that can't be read again: %v", err)
	}
}

// What compose-go makes of a folder has to be right too, not only the text.
func TestFoldersThatComposeUnderstood(t *testing.T) {
	bind := &types.ServiceVolumeBind{}
	for _, c := range []struct {
		name   string
		volume types.ServiceVolumeConfig
		want   string
	}{
		{"its own", types.ServiceVolumeConfig{Type: "bind", Source: "/srv/apps/some-app/db", Bind: bind}, ""},
		{"a volume of Docker", types.ServiceVolumeConfig{Type: "volume", Source: "/srv/apps/some-app/db", Bind: bind}, "volume"},
		{"no options", types.ServiceVolumeConfig{Type: "bind", Source: "/srv/apps/some-app/db"}, "volume"},
		{"another app", types.ServiceVolumeConfig{Type: "bind", Source: "/srv/apps/other/db", Bind: bind}, "volume"},
		{"a name alone", types.ServiceVolumeConfig{Type: "bind", Source: "db", Bind: bind}, "volume"},
		{"the folder of acasa", types.ServiceVolumeConfig{Type: "bind", Source: "/srv/apps/some-app/.acasa", Bind: bind}, "volume"},
	} {
		c.volume.Target = "/db"
		app := example()
		app.Data = []string{"db"}
		project := &types.Project{Services: types.Services{"app": {
			Image: image, Volumes: []types.ServiceVolumeConfig{c.volume},
		}}}
		if err := checkProject(project, app); code(err) != c.want {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
}

func TestDollarsInNamesStay(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("a$b: [c$d, {e$f: $$}]"), &doc); err != nil {
		t.Fatal(err)
	}
	doubleDollars(&doc)
	got, err := yaml.Marshal(&doc)
	if err != nil {
		t.Fatal(err)
	}
	if want := "a$b: [c$$d, {e$f: $$$$}]\n"; string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestLoadKnowsOnlyItsValues(t *testing.T) {
	t.Setenv("NOPE", "from the server")
	for _, value := range []string{"${NOPE}", "$NOPE", "${NOPE:-text}"} {
		file := []byte("services: {app: {image: x, user: \"" + value + "\"}}")
		if _, err := load(t.Context(), "some-app", file, nil); err == nil || !strings.Contains(err.Error(), "NOPE") {
			t.Errorf("%s: got %v", value, err)
		}
	}
}

// The name of the app's folder can't be given another value.
func TestValueForTheFolder(t *testing.T) {
	for line, want := range map[string]string{
		`volumes: ["${APP_DATA}/db:/x"]`:    "volume",
		`environment: {A: "${APP_DATA}"}`:   "variable",
		`environment: {A: "${APP_DATA}/x"}`: "variable",
	} {
		app := example()
		app.Data = []string{"db"}
		app.Values = map[string]string{"APP_DATA": "/etc"}
		_, err := Check(t.Context(), []byte("services: {app: {image: \""+image+"\", "+line+"}}"), app)
		if code(err) != want {
			t.Errorf("%s: got %v, want %q", line, err, want)
		}
	}
}

// The text of compose-go can repeat any part of the file, after it filled in secrets.
func TestComposeErrorWithSecrets(t *testing.T) {
	compose := []byte("services: {app: {image: \"" + image + "\", restart: [seven-quiet-windows]}}")
	app := example()
	_, open := Check(t.Context(), compose, app)
	app.Values = map[string]string{"SECRET_DB": "x"}
	_, hidden := Check(t.Context(), compose, app)
	if code(open) != "compose" || code(hidden) != "compose" {
		t.Fatalf("got %v and %v", open, hidden)
	}
	if !strings.Contains(open.Error(), "restart") || strings.Contains(hidden.Error(), "restart") {
		t.Errorf("got %v and %v", open, hidden)
	}
}
