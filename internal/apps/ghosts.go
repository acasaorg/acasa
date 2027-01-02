package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// A power cut shortly after a container was removed can bring its files back, but not
// its layer. Docker 29 then lists the container at every start and knows nothing else
// about it: it can't be started, and it can't be removed. Compose finds it in the
// project and fails each time. Such a ghost stays in its project, and the app goes on
// in the next one: acasa-<id>, then acasa-<id>_2. No ID of an app has a "_".
const (
	maxProjects = 20
	// At most. Whoever calls usually waits less, and tries again.
	longestStop = 11 * time.Minute
)

func projectName(project string, n int) string {
	if n == 1 {
		return project
	}
	return fmt.Sprintf("%s_%d", project, n)
}

type listed struct {
	ID     string            `json:"Id"` //nolint:tagliatelle // Docker's own name
	State  string            `json:"State"`
	Status string            `json:"Status"`
	Labels map[string]string `json:"Labels"`
}

const projectLabel = "com.docker.compose.project"

func (c listed) project() string { return c.Labels[projectLabel] }

// lives says whether it may write to the data of the app.
func (c listed) lives() bool { return !slices.Contains([]string{"created", "exited", "dead"}, c.State) }

// where is what Docker has of an app.
type where struct {
	project string // the one without ghosts that Compose can use
	now     []listed
	// Containers in the other projects, and the names of those that have any.
	stranded []listed
	others   []string
}

// find looks into every project of an app at once, or a container that runs in one of
// them could be missed, and a second one would use the same data.
func (r *DockerRuntime) find(ctx context.Context, project string) (where, error) {
	known, haunted, err := r.byProject(ctx, project)
	if err != nil {
		return where{}, err
	}
	w := where{}
	for n := 1; n <= maxProjects; n++ {
		name := projectName(project, n)
		// The newest one with containers is where the app went last.
		if !haunted[name] && (w.project == "" || len(known[name]) > 0) {
			w.project = name
		}
	}
	if w.project == "" {
		return where{}, errors.New("docker lists too many containers of this app that it doesn't know")
	}
	w.now = known[w.project]
	for n := 1; n <= maxProjects; n++ {
		if name := projectName(project, n); name != w.project && (haunted[name] || len(known[name]) > 0) {
			w.others = append(w.others, name)
			w.stranded = append(w.stranded, known[name]...)
		}
	}
	return w, nil
}

// byProject returns the containers that Docker knows, and the projects with a ghost.
func (r *DockerRuntime) byProject(ctx context.Context, project string) (known map[string][]listed, haunted map[string]bool, _ error) {
	all, err := r.list(ctx, project)
	if err != nil {
		return nil, nil, err
	}
	known, haunted = map[string][]listed{}, map[string]bool{}
	missing := map[string]bool{}
	for _, c := range all {
		is := c.State == "running"
		if !is {
			if is, err = r.knows(ctx, c.ID); err != nil {
				return nil, nil, err
			}
		}
		if is {
			known[c.project()] = append(known[c.project()], c)
		} else {
			missing[c.ID] = true
		}
	}
	if len(missing) > 0 { // or it was removed just now
		if all, err = r.list(ctx, project); err != nil {
			return nil, nil, err
		}
		for _, c := range all {
			if missing[c.ID] {
				haunted[c.project()] = true
			}
		}
	}
	return known, haunted, nil
}

// settle returns the project that Compose can use. What else ran beside a ghost is
// removed, or two containers would use the same data. All data is in folders.
func (r *DockerRuntime) settle(ctx context.Context, project string, volumes bool) (string, error) {
	w, err := r.find(ctx, project)
	if err != nil {
		return "", err
	}
	if len(w.others) > 0 {
		slog.Warn("docker has containers of this app in other projects, so they are removed where it knows them", "project", w.project, "others", w.others)
	}
	for _, c := range w.stranded {
		// Stopped first, so that a database can finish, in the time that the app asks for.
		if err := r.change(ctx, http.MethodPost, "/containers/"+url.PathEscape(c.ID)+"/stop"); err != nil && c.lives() {
			return "", err
		}
		with := "?force=1"
		if volumes {
			with += "&v=1"
		}
		err := r.change(ctx, http.MethodDelete, "/containers/"+url.PathEscape(c.ID)+with)
		if err != nil && c.lives() {
			return "", err
		}
		if err != nil { // it does nothing, so the app goes on without it
			slog.Warn("an old container of an app is still there", "container", c.ID, "error", err)
		}
	}
	for _, name := range w.others { // the network has the same name in every project
		if err := r.forgetNetworks(ctx, name); err != nil {
			// Somebody else may use it. Compose takes it as it is.
			slog.Warn("an old network of an app is still there", "project", name, "error", err)
		}
	}
	return w.project, nil
}

func (r *DockerRuntime) forgetNetworks(ctx context.Context, project string) error {
	var networks []struct {
		ID string `json:"Id"` //nolint:tagliatelle // Docker's own name
	}
	if err := r.ask(ctx, "/networks?filters="+withLabel(projectLabel+"="+project), &networks); err != nil {
		return err
	}
	for _, n := range networks {
		if err := r.change(ctx, http.MethodDelete, "/networks/"+url.PathEscape(n.ID)); err != nil {
			return err
		}
	}
	return nil
}

func withLabel(label string) string {
	filters, err := json.Marshal(map[string][]string{"label": {label}})
	if err != nil {
		panic(err) // it is only text
	}
	return url.QueryEscape(string(filters))
}

// list returns the containers in all projects of an app.
func (r *DockerRuntime) list(ctx context.Context, project string) (all []listed, _ error) {
	if err := r.ask(ctx, "/containers/json?all=1&filters="+withLabel(projectLabel), &all); err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for n := 1; n <= maxProjects; n++ {
		names[projectName(project, n)] = true
	}
	return slices.DeleteFunc(all, func(c listed) bool { return !names[c.project()] }), nil
}

// Containers returns how the containers of a Compose project are, without starting
// Compose.
func (r *DockerRuntime) Containers(ctx context.Context, project string) ([]ContainerStatus, error) {
	w, err := r.find(ctx, project)
	if err != nil {
		return nil, err
	}
	all := w.now
	for _, c := range w.stranded {
		if c.State == "running" || len(w.now) == 0 {
			all = append(all, c)
		}
	}
	out := make([]ContainerStatus, 0, len(all))
	for _, c := range all {
		out = append(out, ContainerStatus{Service: c.Labels["com.docker.compose.service"], State: c.State, Status: c.Status})
	}
	slices.SortFunc(out, func(a, b ContainerStatus) int { return strings.Compare(a.Service, b.Service) })
	return out, nil
}

func (r *DockerRuntime) knows(ctx context.Context, id string) (bool, error) {
	err := r.ask(ctx, "/containers/"+url.PathEscape(id)+"/json", &struct{}{})
	switch {
	case errors.Is(err, errNotThere):
		return false, nil
	case errors.Is(err, errBroken):
		return true, nil // Compose may still remove it, and says why if it can't
	}
	return err == nil, err
}

var (
	errNotThere = errors.New("docker has no such thing")
	errBroken   = fmt.Errorf("%w: it has a problem of its own", ErrDockerUnavailable)
)

func (r *DockerRuntime) ask(ctx context.Context, path string, answer any) error {
	ctx, cancel := context.WithTimeout(ctx, dockerQueryTimeout)
	defer cancel()
	res, err := r.request(ctx, r.httpClient, http.MethodGet, path)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return errNotThere
	case http.StatusInternalServerError:
		return errBroken
	default:
		return fmt.Errorf("%w: it answered HTTP %d", ErrDockerUnavailable, res.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxDockerJSONBytes)).Decode(answer); err != nil {
		return fmt.Errorf("decode what docker answered: %w", err)
	}
	return nil
}

// change is right also when there was nothing to change.
func (r *DockerRuntime) change(ctx context.Context, method, path string) error {
	ctx, cancel := context.WithTimeout(ctx, longestStop)
	defer cancel()
	slow := *r.httpClient
	slow.Timeout = 0 // ctx ends it
	res, err := r.request(ctx, &slow, method, path)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 && res.StatusCode != http.StatusNotModified && res.StatusCode != http.StatusNotFound {
		return fmt.Errorf("docker answered HTTP %d", res.StatusCode)
	}
	return nil
}

func (r *DockerRuntime) request(ctx context.Context, client *http.Client, method, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDockerUnavailable, err)
	}
	return res, nil
}
