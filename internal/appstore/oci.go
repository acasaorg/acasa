package appstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// ImageRef is a parsed container image reference used by the built-in OCI digest checker.
type ImageRef struct {
	Registry     string
	Repository   string
	Tag          string
	PinnedDigest string
}

// DigestCheck reports whether a newer manifest digest exists for an image tag.
type DigestCheck struct {
	Image           string `json:"image"`
	CurrentDigest   string `json:"current_digest,omitempty"`
	RemoteDigest    string `json:"remote_digest"`
	UpdateAvailable bool   `json:"update_available"`
}

var bearerParamRe = regexp.MustCompile(`([a-zA-Z0-9_]+)="([^"]*)"`)

const manifestAcceptHeader = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

// ParseImageRef parses an OCI image string like "ghcr.io/org/app:1.2@sha256:...".
func ParseImageRef(raw string) (ImageRef, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ImageRef{}, errors.New("empty image reference")
	}
	var digest string
	if idx := strings.Index(s, "@"); idx >= 0 {
		digest = s[idx+1:]
		s = s[:idx]
	}

	tag := "latest"
	lastSlash := strings.LastIndex(s, "/")
	if colon := strings.LastIndex(s, ":"); colon > lastSlash {
		tag = s[colon+1:]
		s = s[:colon]
	}

	registry := "registry-1.docker.io"
	repo := s
	if slash := strings.Index(s, "/"); slash > 0 {
		first := s[:slash]
		if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
			registry = first
			repo = s[slash+1:]
		}
	}
	if registry == "docker.io" || registry == "index.docker.io" {
		registry = "registry-1.docker.io"
	}
	if registry == "registry-1.docker.io" && !strings.Contains(repo, "/") {
		repo = "library/" + repo
	}
	if repo == "" || tag == "" {
		return ImageRef{}, fmt.Errorf("invalid image reference %q", raw)
	}
	return ImageRef{Registry: registry, Repository: repo, Tag: tag, PinnedDigest: digest}, nil
}

// CheckImageDigest queries an OCI registry's manifest endpoint with a lightweight
// HEAD request (handling standard Bearer token challenges) to detect whether a
// container image tag has a newer digest without running Watchtower.
func CheckImageDigest(ctx context.Context, client *http.Client, rawImage string, scheme string) (DigestCheck, error) {
	ref, err := ParseImageRef(rawImage)
	if err != nil {
		return DigestCheck{}, err
	}
	if client == nil {
		client = http.DefaultClient
	}
	if scheme == "" {
		scheme = "https"
	}
	manifestURL := fmt.Sprintf("%s://%s/v2/%s/manifests/%s", scheme, ref.Registry, ref.Repository, url.PathEscape(ref.Tag))

	digest, challenge, err := headManifest(ctx, client, manifestURL, "")
	if err != nil {
		return DigestCheck{}, err
	}
	if digest == "" && challenge != "" {
		token, err := fetchBearerToken(ctx, client, challenge)
		if err != nil {
			return DigestCheck{}, err
		}
		digest, _, err = headManifest(ctx, client, manifestURL, token)
		if err != nil {
			return DigestCheck{}, err
		}
	}
	if digest == "" {
		return DigestCheck{}, errors.New("registry did not return Docker-Content-Digest")
	}
	return DigestCheck{
		Image:           rawImage,
		CurrentDigest:   ref.PinnedDigest,
		RemoteDigest:    digest,
		UpdateAvailable: ref.PinnedDigest != "" && !strings.EqualFold(ref.PinnedDigest, digest),
	}, nil
}

func headManifest(ctx context.Context, client *http.Client, targetURL, bearer string) (digest string, challenge string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, targetURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Accept", manifestAcceptHeader)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode == http.StatusUnauthorized {
		return "", resp.Header.Get("WWW-Authenticate"), nil
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("registry returned HTTP %d", resp.StatusCode)
	}
	return strings.TrimSpace(resp.Header.Get("Docker-Content-Digest")), "", nil
}

func fetchBearerToken(ctx context.Context, client *http.Client, header string) (string, error) {
	params := map[string]string{}
	for _, match := range bearerParamRe.FindAllStringSubmatch(header, -1) {
		params[strings.ToLower(match[1])] = match[2]
	}
	realm := params["realm"]
	if realm == "" {
		return "", errors.New("registry bearer challenge missing realm")
	}
	u, err := url.Parse(realm)
	if err != nil {
		return "", err
	}
	q := u.Query()
	if svc := params["service"]; svc != "" {
		q.Set("service", svc)
	}
	if scope := params["scope"]; scope != "" {
		q.Set("scope", scope)
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token endpoint returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&payload); err != nil {
		return "", err
	}
	if payload.Token != "" {
		return payload.Token, nil
	}
	if payload.AccessToken != "" {
		return payload.AccessToken, nil
	}
	return "", errors.New("token endpoint returned empty token")
}
