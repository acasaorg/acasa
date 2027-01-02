package apps

import (
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// The whole file that Compose gets, for one app with everything in it.
func TestWrittenFile(t *testing.T) {
	app := example()
	app.Data = []string{"db"}
	app.Ports = []Port{{Service: "app", Number: 53, Protocol: "udp"}}
	app.Values = map[string]string{"SECRET_DB": "a$b${HOME}"}
	file, err := Check(t.Context(), []byte(`
services:
  app:
    image: `+image+`
    command: ["echo", "$${HOME}"]
    environment: {URL: "postgres://x:${SECRET_DB}@db/$$x"}
    volumes: ["${APP_DATA}/db:/db:ro"]
`), app)
	if err != nil {
		t.Fatal(err)
	}
	want := `name: acasa-some-app
services:
    app:
        command:
            - echo
            - $${HOME}
        environment:
            URL: postgres://x:a$$b$${HOME}@db/$$x
        image: ` + image + `
        networks:
            default: null
        volumes:
            - type: bind
              source: /srv/apps/some-app/db
              target: /db
              read_only: true
              bind:
                create_host_path: false
        ports:
            - mode: ingress
              host_ip: 127.0.0.1
              target: 80
              published: "20000"
              protocol: tcp
            - mode: ingress
              target: 53
              published: "53"
              protocol: udp
networks:
    default:
        name: acasa-some-app_default
`
	if string(file) != want {
		t.Errorf("got:\n%s", file)
	}
}

// A secret may stand only in values of environment, and an error never shows it.
func TestValues(t *testing.T) {
	for name, line := range map[string]string{
		"command":     `command: ["x", "${SECRET_DB}"]`,
		"healthcheck": `healthcheck: {test: "${SECRET_DB}"}`,
		"label":       `labels: {a: "${SECRET_DB}"}`,
		"user":        `user: "${SECRET_DB}"`,
		"name":        `environment: {"DB_${SECRET_DB}": "1"}`,
		"list":        `environment: ["DB_${SECRET_DB}=1"]`,
		"folder":      `volumes: ["${SECRET_DB}:/x"]`,
		"target":      `volumes: ["${APP_DATA}/db:/${SECRET_DB}"]`,
		"in reserve":  `environment: {A: "${SECRET_DB:-x}"}`,
		"broken":      `restart: [], environment: {A: "${SECRET_DB}"}`,
	} {
		t.Run(name, func(t *testing.T) {
			app := example()
			app.Values = map[string]string{"SECRET_DB": "seven-quiet-windows"}
			_, err := Check(t.Context(), []byte("services: {app: {image: \""+image+"\", "+line+"}}"), app)
			if err == nil {
				t.Fatal("accepted")
			}
			if strings.Contains(err.Error(), "seven-quiet-windows") {
				t.Errorf("the error shows the secret: %v", err)
			}
		})
	}
}

func TestPorts(t *testing.T) {
	compose := []byte("services: {app: {image: \"" + image + "\"}}")
	for _, c := range []struct {
		name, want string
		change     func(*App)
	}{
		{"free ports", "", func(a *App) { a.Web.Host, a.Ports = 1024, []Port{{"app", 1, "tcp"}, {"app", 65535, "udp"}} }},
		{"acasa on another port", "port", func(a *App) { a.Ports = []Port{{"app", 8080, "tcp"}} }},
		{"SSH on another port", "port", func(a *App) { a.Ports = []Port{{"app", 2222, "tcp"}} }},
		{"the page on acasa's port", "port", func(a *App) { a.Web.Host = 8080 }},
		{"the page on the port of SSH", "port", func(a *App) { a.Web.Host = 2222 }},
		{"nobody looked up the ports", "app", func(a *App) { a.ServerPorts = nil }},
		{"the usual port of SSH", "port", func(a *App) { a.Ports = []Port{{"app", 22, "tcp"}} }},
		{"HTTP", "port", func(a *App) { a.Web.Port, a.Ports = 81, []Port{{"app", 80, "tcp"}} }},
		{"HTTPS", "port", func(a *App) { a.Ports = []Port{{"app", 443, "tcp"}} }},
		{"HTTP/3", "port", func(a *App) { a.Ports = []Port{{"app", 443, "udp"}} }},
		{"any port", "port", func(a *App) { a.Ports = []Port{{"app", 0, "tcp"}} }},
		{"another protocol", "port", func(a *App) { a.Ports = []Port{{"app", 53, "sctp"}} }},
		{"the page's own port open", "port", func(a *App) { a.Ports = []Port{{"app", a.Web.Host, "tcp"}} }},
		{"no port for the page", "port", func(a *App) { a.Web.Host = 0 }},
		{"no port in the container", "port", func(a *App) { a.Web.Port = 0 }},
		{"a page on a port of the system", "port", func(a *App) { a.Web.Host = 1023 }},
		{"the first gateway port", "port", func(a *App) { a.Web.Host = 8100 }},
		{"the last gateway port", "port", func(a *App) { a.Web.Host = 8999 }},
		{"the first reserved 18000 port", "port", func(a *App) { a.Web.Host = 18000 }},
		{"the last reserved 18000 port", "port", func(a *App) { a.Web.Host = 18999 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			app := example()
			c.change(&app)
			if _, err := Check(t.Context(), compose, app); code(err) != c.want {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestFolderBelowAcasa(t *testing.T) {
	app := example()
	app.Folder = "/var/lib/acasa/apps/some-app"
	if _, err := Check(t.Context(), []byte("services: {app: {image: \""+image+"\"}}"), app); err != nil {
		t.Error(err)
	}
}

func TestAppThatHostdGotWrong(t *testing.T) {
	compose := []byte("services: {app: {image: \"" + image + "\"}}")
	for name, change := range map[string]func(*App){
		"no ID":                          func(a *App) { a.ID = "" },
		"an ID that is too long":         func(a *App) { a.ID = strings.Repeat("a", 64) },
		"an ID with a path":              func(a *App) { a.ID = "../x" },
		"no folder":                      func(a *App) { a.Folder = "" },
		"the whole server":               func(a *App) { a.Folder = "/" },
		"a folder of the system":         func(a *App) { a.Folder = "/etc/apps/some-app" },
		"the folder of Docker":           func(a *App) { a.Folder = "/var/lib/docker/volumes" },
		"the folder of acasa":            func(a *App) { a.Folder = "/var/lib/acasa/hostd" },
		"a folder next to those of apps": func(a *App) { a.Folder = "/var/lib/acasa/apps-x/y" },
		"a relative folder":              func(a *App) { a.Folder = "srv/apps" },
		"a way back":                     func(a *App) { a.Folder = "/srv/apps/../../etc" },
		"a colon in the folder":          func(a *App) { a.Folder = "/srv/apps:/x" },
		"a dollar in the folder":         func(a *App) { a.Folder = "/srv/${HOME}" },
	} {
		t.Run(name, func(t *testing.T) {
			app := example()
			change(&app)
			if _, err := Check(t.Context(), compose, app); code(err) != "app" {
				t.Errorf("got %v", err)
			}
		})
	}
}

func FuzzCheck(f *testing.F) {
	for _, c := range cases(f) {
		f.Add(c.Compose)
	}
	app := example()
	app.Data = []string{"db"}
	app.Values = map[string]string{"SECRET_DB": "a$b"}
	f.Add("services: {app: {image: \"" + image + "\", environment: {A: \"$$${SECRET_DB}\"}, volumes: [\"${APP_DATA}/db:/db\"]}}")
	f.Fuzz(func(t *testing.T, compose string) {
		app := app
		if !strings.Contains(compose, "${APP_DATA}/db") {
			app.Data = nil // or every file without a folder would be refused
		}
		file, err := Check(t.Context(), []byte(compose), app)
		if err != nil {
			return
		}
		// Read with nothing but YAML, so a mistake of the check can't hide here.
		var out struct {
			Name     string
			Networks map[string]struct{ Name string }
			Services map[string]map[string]any
			Rest     map[string]any `yaml:",inline"`
		}
		if err := yaml.Unmarshal(file, &out); err != nil {
			t.Fatal(err)
		}
		if out.Name != Project(app.ID) || len(out.Rest) > 0 || len(out.Networks) > 1 {
			t.Fatalf("accepted:\n%s", file)
		}
		for _, s := range out.Services {
			for field := range s {
				if !slices.Contains(fromCatalogue, "services.*."+field) && field != "networks" && field != "ports" {
					t.Fatalf("%s accepted:\n%s", field, file)
				}
			}
			if s["privileged"] == true || s["network_mode"] != nil {
				t.Fatalf("more power accepted:\n%s", file)
			}
			if name, _ := s["image"].(string); !pinned.MatchString(name) {
				t.Fatalf("image accepted:\n%s", file)
			}
			volumes, _ := s["volumes"].([]any)
			for _, v := range volumes {
				if m, _ := v.(map[string]any); m["type"] != "bind" || m["source"] != "/srv/apps/some-app/db" {
					t.Fatalf("folder accepted:\n%s", file)
				}
			}
		}
	})
}
