package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/acasaorg/acasa/internal/platform"
)

const (
	// DefaultDockerSocket is the standard Linux Docker daemon Unix socket.
	DefaultDockerSocket = "/var/run/docker.sock"

	dockerPingTimeout   = 3 * time.Second
	dockerQueryTimeout  = 10 * time.Second
	imageRemoveTimeout  = 2 * time.Minute
	healthReqTimeout    = 5 * time.Second
	healthPollInterval  = 500 * time.Millisecond
	maxDockerJSONBytes  = 2 << 20
	maxHealthCheckDrain = 4 << 10
)

// ErrDockerUnavailable reports that the Docker daemon could not be reached.
var ErrDockerUnavailable = errors.New("docker is not running or unreachable")

// ErrHealthCheckFailed reports that an app did not answer its HTTP health check.
var ErrHealthCheckFailed = errors.New("app health check failed")

// ContainerStatus summarizes one container belonging to an app's Compose project.
type ContainerStatus struct {
	Service string
	State   string // e.g. "running", "exited", "created", "restarting"
	Status  string // e.g. "Up 5 seconds (healthy)"
}

// Runtime abstracts Docker and Compose operations so acasa-hostd can be tested
// without a live Docker daemon and run safely in --fake mode.
type Runtime interface {
	Ping(ctx context.Context) error
	DataRoot(ctx context.Context) (string, error)
	Containers(ctx context.Context, project string) ([]ContainerStatus, error)
	Pull(ctx context.Context, dir, project, composeFile string) error
	Up(ctx context.Context, dir, project, composeFile string, pullNever bool) error
	Stop(ctx context.Context, dir, project, composeFile string) error
	Start(ctx context.Context, dir, project, composeFile string) error
	Down(ctx context.Context, dir, project, composeFile string, volumes bool) error
	RemoveImage(ctx context.Context, name string) error
	HealthCheck(ctx context.Context, hostPort uint16, path string) error
}

// DockerRuntime drives the real Docker daemon over a Unix socket and invokes
// the bundled acasa-compose binary via internal/platform.
type DockerRuntime struct {
	ComposeProgram string
	Socket         string
	HealthPoll     time.Duration
	httpClient     *http.Client
	healthClient   *http.Client
}

// NewDockerRuntime constructs a DockerRuntime talking to socket (or
// DefaultDockerSocket if empty) and invoking composeProgram.
func NewDockerRuntime(composeProgram, socket string) *DockerRuntime {
	if socket == "" {
		socket = DefaultDockerSocket
	}
	dialer := &net.Dialer{Timeout: dockerPingTimeout}
	dockerTransport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
	}
	healthTransport := &http.Transport{
		DialContext:       (&net.Dialer{Timeout: healthReqTimeout}).DialContext,
		DisableKeepAlives: true,
	}
	return &DockerRuntime{
		ComposeProgram: composeProgram,
		Socket:         socket,
		HealthPoll:     healthPollInterval,
		httpClient:     &http.Client{Transport: dockerTransport, Timeout: dockerQueryTimeout},
		healthClient: &http.Client{
			Transport: healthTransport,
			Timeout:   healthReqTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// Ping checks whether the Docker daemon responds to GET /_ping.
func (r *DockerRuntime) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, dockerPingTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/_ping", nil)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrDockerUnavailable, err)
	}
	res, err := r.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrDockerUnavailable, err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxHealthCheckDrain))
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: ping returned HTTP %d", ErrDockerUnavailable, res.StatusCode)
	}
	return nil
}

// DataRoot returns Docker's configured DockerRootDir (e.g. /var/lib/docker)
// from GET /info, so acasa-hostd can check free disk space on the filesystem
// where images and container layers actually land.
func (r *DockerRuntime) DataRoot(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, dockerQueryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/info", nil)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrDockerUnavailable, err)
	}
	res, err := r.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrDockerUnavailable, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: info returned HTTP %d", ErrDockerUnavailable, res.StatusCode)
	}
	var info struct {
		DockerRootDir string `json:"DockerRootDir"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxDockerJSONBytes)).Decode(&info); err != nil {
		return "", fmt.Errorf("decode docker info: %w", err)
	}
	return info.DockerRootDir, nil
}

// Containers returns live container status for a Compose project via GET
// /containers/json without spawning a Compose subprocess.
func (r *DockerRuntime) Containers(ctx context.Context, project string) ([]ContainerStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, dockerQueryTimeout)
	defer cancel()
	filters, err := json.Marshal(map[string][]string{
		"label": {"com.docker.compose.project=" + project},
	})
	if err != nil {
		return nil, err
	}
	endpoint := "http://docker/containers/json?all=1&filters=" + url.QueryEscape(string(filters))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDockerUnavailable, err)
	}
	res, err := r.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDockerUnavailable, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: containers returned HTTP %d", ErrDockerUnavailable, res.StatusCode)
	}
	var raw []struct {
		State  string            `json:"State"`
		Status string            `json:"Status"`
		Labels map[string]string `json:"Labels"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxDockerJSONBytes)).Decode(&raw); err != nil {
		return nil, fmt.Errorf("decode docker containers: %w", err)
	}
	out := make([]ContainerStatus, 0, len(raw))
	for _, c := range raw {
		out = append(out, ContainerStatus{
			Service: c.Labels["com.docker.compose.service"],
			State:   c.State,
			Status:  c.Status,
		})
	}
	slices.SortFunc(out, func(a, b ContainerStatus) int {
		return strings.Compare(a.Service, b.Service)
	})
	return out, nil
}

// Pull fetches the pinned images declared in composeFile.
func (r *DockerRuntime) Pull(ctx context.Context, dir, project, composeFile string) error {
	return r.compose(ctx, dir, project, composeFile, "pull", "--quiet")
}

// Up creates and starts containers defined by composeFile. When pullNever is
// true (offline StartApp), Compose never contacts a registry.
func (r *DockerRuntime) Up(ctx context.Context, dir, project, composeFile string, pullNever bool) error {
	args := []string{"up", "-d", "--no-build"}
	if pullNever {
		args = append(args, "--pull", "never")
	}
	return r.compose(ctx, dir, project, composeFile, args...)
}

// Stop stops running containers without removing them or their networks.
func (r *DockerRuntime) Stop(ctx context.Context, dir, project, composeFile string) error {
	return r.compose(ctx, dir, project, composeFile, "stop")
}

// Start starts the containers that are there, and makes none.
func (r *DockerRuntime) Start(ctx context.Context, dir, project, composeFile string) error {
	return r.compose(ctx, dir, project, composeFile, "start")
}

// Down stops and removes containers and networks belonging to the project, and
// with volumes also what Docker itself keeps for its containers.
func (r *DockerRuntime) Down(ctx context.Context, dir, project, composeFile string, volumes bool) error {
	args := []string{"down", "--remove-orphans"}
	if volumes {
		args = append(args, "--volumes")
	}
	return r.compose(ctx, dir, project, composeFile, args...)
}

// RemoveImage deletes an image. One that is gone already, or that a container
// still uses, is no error.
func (r *DockerRuntime) RemoveImage(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, imageRemoveTimeout)
	defer cancel()
	target := url.URL{Scheme: "http", Host: "docker", Path: "/images/" + name}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, target.String(), nil)
	if err != nil {
		return err
	}
	slow := *r.httpClient
	slow.Timeout = 0 // ctx ends it
	res, err := slow.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrDockerUnavailable, err)
	}
	defer func() { _ = res.Body.Close() }()
	switch res.StatusCode {
	case http.StatusOK, http.StatusNotFound, http.StatusConflict:
		return nil
	}
	return fmt.Errorf("docker answered HTTP %d", res.StatusCode)
}

func (r *DockerRuntime) compose(ctx context.Context, dir, project, composeFile string, args ...string) error {
	return platform.Compose{
		Program: r.ComposeProgram,
		Dir:     dir,
		Socket:  r.Socket,
		Project: project,
		File:    composeFile,
		Args:    args,
	}.Run(ctx)
}

// HealthCheck polls http://127.0.0.1:<hostPort><path> without following
// redirects until the app returns HTTP 2xx or ctx expires.
func (r *DockerRuntime) HealthCheck(ctx context.Context, hostPort uint16, path string) error {
	if hostPort == 0 || !strings.HasPrefix(path, "/") {
		return fmt.Errorf("%w: invalid loopback health endpoint", ErrHealthCheckFailed)
	}
	target := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(int(hostPort))) + path
	poll := r.HealthPoll
	if poll <= 0 {
		poll = healthPollInterval
	}

	var lastStatus int
	var lastErr error
	ticker := time.NewTicker(poll)
	defer ticker.Stop()

	for {
		reqCtx, cancel := context.WithTimeout(ctx, healthReqTimeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
		if err != nil {
			cancel()
			return fmt.Errorf("%w: %w", ErrHealthCheckFailed, err)
		}
		res, err := r.healthClient.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxHealthCheckDrain))
			_ = res.Body.Close()
			lastStatus = res.StatusCode
			lastErr = nil
			cancel()
			if res.StatusCode >= 200 && res.StatusCode < 300 {
				return nil
			}
		} else {
			lastErr = err
			cancel()
		}

		select {
		case <-ctx.Done():
			if lastStatus != 0 {
				return fmt.Errorf("%w: last HTTP status %d", ErrHealthCheckFailed, lastStatus)
			}
			if lastErr != nil {
				return fmt.Errorf("%w: %w", ErrHealthCheckFailed, lastErr)
			}
			return fmt.Errorf("%w: %w", ErrHealthCheckFailed, ctx.Err())
		case <-ticker.C:
		}
	}
}
