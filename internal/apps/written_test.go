package apps

import (
	"slices"
	"strings"
	"testing"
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
	want := `name: some-app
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
        name: some-app_default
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

func TestAppThatHostdGotWrong(t *testing.T) {
	compose := []byte("services: {app: {image: \"" + image + "\"}}")
	for name, change := range map[string]func(*App){
		"no ID":                    func(a *App) { a.ID = "" },
		"an ID with a path":        func(a *App) { a.ID = "../x" },
		"no folder":                func(a *App) { a.Folder = "" },
		"the whole server":         func(a *App) { a.Folder = "/" },
		"a folder of the system":   func(a *App) { a.Folder = "/etc/apps/some-app" },
		"the folder of Docker":     func(a *App) { a.Folder = "/var/lib/docker" },
		"a relative folder":        func(a *App) { a.Folder = "srv/apps" },
		"a way back":               func(a *App) { a.Folder = "/srv/apps/../../etc" },
		"a colon in the folder":    func(a *App) { a.Folder = "/srv/apps:/x" },
		"a dollar in the folder":   func(a *App) { a.Folder = "/srv/${HOME}" },
		"no port for the page":     func(a *App) { a.Web.Host = 0 },
		"the first gateway port":   func(a *App) { a.Web.Host = 8100 },
		"the last gateway port":    func(a *App) { a.Web.Host = 8999 },
		"the page's own port open": func(a *App) { a.Ports = []Port{{"app", a.Web.Host, "tcp"}} },
		"another protocol":         func(a *App) { a.Ports = []Port{{"app", 53, "sctp"}} },
	} {
		t.Run(name, func(t *testing.T) {
			app := example()
			change(&app)
			if _, err := Check(t.Context(), compose, app); !slices.Contains([]string{"app", "port"}, code(err)) {
				t.Errorf("got %v", err)
			}
		})
	}
}

// With the server's network, Docker can't open ports, and the app does it itself.
func TestHostNetworkGetsNoPorts(t *testing.T) {
	app := example()
	app.Exceptions = []Exception{{"app", "host-network"}}
	app.Ports = []Port{{"app", 53, "udp"}}
	file, err := Check(t.Context(), []byte("services: {app: {image: \""+image+"\", network_mode: host}}"), app)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(file), "ports") {
		t.Errorf("got:\n%s", file)
	}
}
