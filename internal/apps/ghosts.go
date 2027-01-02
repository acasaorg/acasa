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
	maxProjects       = 20
	stopBeforeRemoval = 30 // seconds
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

// where is what Docker has of an app.
type where struct {
	project string // the one without ghosts that Compose can use
	now     []listed
	// Containers that a ghost has as neighbours, and the projects of the ghosts.
	stranded []listed
	haunted  []string
}

func (r *DockerRuntime) find(ctx context.Context, project string) (where, error) {
	var w where
	for n := 1; n <= maxProjects; n++ {
		name := projectName(project, n)
		known, ghosts, err := r.containersIn(ctx, name)
		switch {
		case err != nil:
			return w, err
		case ghosts > 0:
			w.haunted = append(w.haunted, name)
			w.stranded = append(w.stranded, known...)
		case len(known) > 0:
			w.project, w.now = name, known
			return w, nil
		default:
			if w.project == "" {
				w.project = name
			}
			if n > 1 {
				return w, nil
			}
		}
	}
	if w.project == "" {
		return w, errors.New("docker lists too many containers of this app that it doesn't know")
	}
	return w, nil
}

func (r *DockerRuntime) containersIn(ctx context.Context, project string) (found []listed, ghosts int, _ error) {
	all, err := r.list(ctx, project)
	if err != nil {
		return nil, 0, err
	}
	var missing []string
	for _, c := range all {
		known := c.State == "running"
		if !known {
			if known, err = r.knows(ctx, c.ID); err != nil {
				return nil, 0, err
			}
		}
		if known {
			found = append(found, c)
		} else {
			missing = append(missing, c.ID)
		}
	}
	if len(missing) > 0 { // or it was removed just now
		if all, err = r.list(ctx, project); err != nil {
			return nil, 0, err
		}
		for _, c := range all {
			if slices.Contains(missing, c.ID) {
				ghosts++
			}
		}
	}
	return found, ghosts, nil
}

// settle returns the project that Compose can use. What else ran beside a ghost is
// removed, or two containers would use the same data. All data is in folders.
func (r *DockerRuntime) settle(ctx context.Context, project string) (string, error) {
	w, err := r.find(ctx, project)
	if err != nil {
		return "", err
	}
	if len(w.haunted) > 0 {
		slog.Warn("docker lists a container that it doesn't know, so the app goes on in another project", "project", w.project)
	}
	for _, c := range w.stranded {
		// Stopped first, so that a database can finish.
		if err := r.change(ctx, http.MethodPost, fmt.Sprintf("/containers/%s/stop?t=%d", url.PathEscape(c.ID), stopBeforeRemoval)); err != nil {
			return "", err
		}
		if err := r.change(ctx, http.MethodDelete, "/containers/"+url.PathEscape(c.ID)+"?force=1"); err != nil {
			return "", err
		}
	}
	for _, name := range w.haunted { // the network has the same name in every project
		if err := r.forgetNetworks(ctx, name); err != nil {
			return "", err
		}
	}
	return w.project, nil
}

func (r *DockerRuntime) forgetNetworks(ctx context.Context, project string) error {
	var networks []struct {
		ID string `json:"Id"` //nolint:tagliatelle // Docker's own name
	}
	if err := r.ask(ctx, "/networks?filters="+inProject(project), &networks); err != nil {
		return err
	}
	for _, n := range networks {
		if err := r.change(ctx, http.MethodDelete, "/networks/"+url.PathEscape(n.ID)); err != nil {
			return err
		}
	}
	return nil
}

func inProject(project string) string {
	filters, err := json.Marshal(map[string][]string{"label": {"com.docker.compose.project=" + project}})
	if err != nil {
		panic(err) // it is only text
	}
	return url.QueryEscape(string(filters))
}

func (r *DockerRuntime) list(ctx context.Context, project string) (all []listed, _ error) {
	return all, r.ask(ctx, "/containers/json?all=1&filters="+inProject(project), &all)
}

// Containers returns how the containers of a Compose project are, without starting
// Compose.
func (r *DockerRuntime) Containers(ctx context.Context, project string) ([]ContainerStatus, error) {
	w, err := r.find(ctx, project)
	if err != nil {
		return nil, err
	}
	all := slices.Concat(w.now, w.stranded)
	out := make([]ContainerStatus, 0, len(all))
	for _, c := range all {
		out = append(out, ContainerStatus{Service: c.Labels["com.docker.compose.service"], State: c.State, Status: c.Status})
	}
	slices.SortFunc(out, func(a, b ContainerStatus) int { return strings.Compare(a.Service, b.Service) })
	return out, nil
}

func (r *DockerRuntime) knows(ctx context.Context, id string) (bool, error) {
	err := r.ask(ctx, "/containers/"+url.PathEscape(id)+"/json", &struct{}{})
	if errors.Is(err, errNotThere) {
		return false, nil
	}
	return err == nil, err
}

var errNotThere = errors.New("docker has no such thing")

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
	ctx, cancel := context.WithTimeout(ctx, 2*stopBeforeRemoval*time.Second)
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
