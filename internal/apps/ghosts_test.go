package apps

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// haunted is a Docker that lists containers which it doesn't know.
type haunted struct {
	*testing.T
	*DockerRuntime
	all    map[string][]string // the IDs by project. A "ghost" is unknown, and "up-" runs
	did    []string
	passes string // listed once, and then removed
	log    string
}

func newHaunted(t *testing.T, all map[string][]string) *haunted {
	t.Helper()
	dir := t.TempDir()
	h := &haunted{T: t, all: all, log: filepath.Join(dir, "log")}
	sock, program := filepath.Join(dir, "d.sock"), filepath.Join(dir, "compose")
	if err := os.WriteFile(program, []byte("#!/bin/sh\necho \"$4 $7\" >> "+h.log+"\n"), 0o700); err != nil { //nolint:gosec // it has to run
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(h.docker), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	h.DockerRuntime = NewDockerRuntime(program, sock)
	return h
}

func (h *haunted) docker(w http.ResponseWriter, r *http.Request) {
	project := func() string {
		_, after, _ := strings.Cut(r.URL.Query().Get("filters"), "project=")
		name, _, _ := strings.Cut(after, `"`)
		return name
	}
	parts := strings.Split(r.URL.Path, "/")
	switch {
	case r.Method != http.MethodGet:
		h.did = append(h.did, r.Method+" "+r.URL.Path)
		if strings.HasPrefix(parts[2], "broken") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if r.Method == http.MethodDelete && parts[1] == "containers" {
			for name, ids := range h.all {
				h.all[name] = slices.DeleteFunc(ids, func(id string) bool { return id == parts[2] })
			}
		}
		if parts[1] == "networks" { // a container of the owner uses it
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.URL.Path == "/containers/json":
		list := []map[string]any{}
		for project, ids := range h.all {
			for _, id := range ids {
				state := "exited"
				if strings.HasPrefix(id, "up-") {
					state = "running"
				}
				list = append(list, map[string]any{"Id": id, "State": state, "Labels": map[string]string{
					"com.docker.compose.service": id, "com.docker.compose.project": project,
				}})
			}
		}
		_ = json.NewEncoder(w).Encode(list)
	case parts[1] == "containers":
		if parts[2] == h.passes {
			h.all = map[string][]string{}
		}
		if strings.HasPrefix(parts[2], "ghost") || parts[2] == h.passes {
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(parts[2], "broken") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("{}"))
	case parts[1] == "networks":
		_ = json.NewEncoder(w).Encode([]map[string]any{{"Id": "net-" + project()}})
	}
}

func (h *haunted) wants(project string, did ...string) {
	h.Helper()
	h.did = nil
	_ = os.Remove(h.log)
	if err := h.Up(h.Context(), filepath.Dir(h.log), "acasa-app", h.log, true); err != nil {
		h.Fatal(err)
	}
	raw, err := os.ReadFile(h.log)
	if got := strings.TrimSpace(string(raw)); err != nil || got != project+" up" {
		h.Errorf("Compose got %q (%v), want the project %s", got, err, project)
	}
	if !slices.Equal(h.did, did) {
		h.Errorf("Docker got %q, want %q", h.did, did)
	}
}

func TestContainersThatDockerDoesNotKnow(t *testing.T) {
	nothing := newHaunted(t, map[string][]string{})
	nothing.wants("acasa-app")
	nothing.all["acasa-app"] = []string{"old"}
	nothing.wants("acasa-app")

	h := newHaunted(t, map[string][]string{"acasa-app": {"ghost", "up-database"}})
	if all, err := h.Containers(t.Context(), "acasa-app"); err != nil || len(all) != 1 || all[0].State != "running" {
		t.Errorf("got %v, %v", all, err)
	}
	h.wants("acasa-app_2", "POST /containers/up-database/stop", "DELETE /containers/up-database", "DELETE /networks/net-acasa-app")
	h.all["acasa-app_2"] = []string{"up-web"}
	h.wants("acasa-app_2", "DELETE /networks/net-acasa-app")
	if all, err := h.Containers(t.Context(), "acasa-app"); err != nil || len(all) != 1 || all[0].Service != "up-web" {
		t.Errorf("got %v, %v", all, err)
	}

	// Somebody repaired Docker: the app stays where it is, and nothing runs twice.
	h.all["acasa-app"] = nil
	h.wants("acasa-app_2")
	// The same happens again.
	h.all["acasa-app"], h.all["acasa-app_2"] = []string{"ghost"}, []string{"ghost2"}
	h.wants("acasa-app_3", "DELETE /networks/net-acasa-app", "DELETE /networks/net-acasa-app_2")

	// Only the ghost in the middle went away.
	h.all = map[string][]string{"acasa-app": {"ghost"}, "acasa-app_3": {"up-web"}}
	h.wants("acasa-app_3", "DELETE /networks/net-acasa-app")
	// Docker knows an old container again, and another app has a similar name.
	h.all = map[string][]string{"acasa-app": {"old"}, "acasa-app_2": {"up-web"}, "acasa-app-too": {"up-other"}, "acasa-app_x": {"up-foreign"}}
	if all, err := h.Containers(t.Context(), "acasa-app"); err != nil || len(all) != 1 || all[0].Service != "up-web" {
		t.Errorf("got %v, %v", all, err)
	}
	h.wants("acasa-app_2", "POST /containers/old/stop", "DELETE /containers/old", "DELETE /networks/net-acasa-app")

	broken := newHaunted(t, map[string][]string{"acasa-app": {"broken"}})
	broken.wants("acasa-app")
	// It stands beside a ghost, and doesn't hold up the app.
	broken.all = map[string][]string{"acasa-app": {"ghost", "broken", "up-web"}}
	broken.wants("acasa-app_2", "POST /containers/broken/stop", "DELETE /containers/broken",
		"POST /containers/up-web/stop", "DELETE /containers/up-web", "DELETE /networks/net-acasa-app")

	gone := newHaunted(t, map[string][]string{"acasa-app": {"old"}})
	gone.passes = "old"
	gone.wants("acasa-app") // it was removed between the two questions
}
