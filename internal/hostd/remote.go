package hostd

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/release"
)

const (
	actionRemoteOn  = "turn-on-remote-access"
	actionRemoteOff = "turn-off-remote-access"

	// remoteDir has one file for the provider that an admin wants. The units of a
	// provider do nothing without theirs.
	remoteDir = "remote"
	// remoteAsk makes acasa-remote.path start and stop the units.
	remoteAsk = "change-remote"

	tailscale       = "tailscale"
	headscale       = "headscale"
	tailscaleServer = "https://controlplane.tailscale.com"

	longestKey = 1024
)

var (
	remoteProviders = []string{tailscale, headscale}
	remoteName      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// remoteApproval is what an admin has proven. systemd hands it to the program of the
// provider, which connects to nothing else, whatever acasad says.
type remoteApproval struct {
	// ID is another one each time. So the program never goes on with the account of an
	// earlier approval.
	ID     string `json:"id"`
	Server string `json:"server"`
	Name   string `json:"name"`
	// KeySum is the SHA-256 of the key, or empty when a person signs in on a page.
	// A key is long and random, so nobody can guess it from this.
	KeySum string `json:"key_sha256,omitempty"`
}

func (s *Server) planRemote(req *hostdv1.SetRemoteAccess) (plan, error) {
	provider := req.GetProvider()
	anybody := func(string) error { return nil }
	if provider == "" {
		return plan{action: actionRemoteOff, about: details{}, allowed: anybody, run: func(string) error { return s.setRemote("", remoteApproval{}) }}, nil
	}
	if !slices.Contains(remoteProviders, provider) {
		return plan{}, refuse(codes.InvalidArgument, "UNKNOWN_PROVIDER", "this version doesn't know the provider")
	}
	wanted := remoteApproval{Server: tailscaleServer, Name: req.GetName()}
	if provider == headscale {
		if wanted.Server = remoteServer(req.GetServer()); wanted.Server == "" {
			return plan{}, refuse(codes.InvalidArgument, "BAD_SERVER", "the address of the server has to be https:// and a name")
		}
	} else if req.GetServer() != "" {
		return plan{}, refuse(codes.InvalidArgument, "BAD_SERVER", "Tailscale has only one server")
	}
	if !remoteName.MatchString(wanted.Name) {
		return plan{}, refuse(codes.InvalidArgument, "BAD_NAME", "the name has to be lower-case letters, digits and dashes")
	}
	key := req.GetKey()
	if len(key) > longestKey || strings.TrimSpace(key) != key {
		return plan{}, refuse(codes.InvalidArgument, "BAD_KEY", "the key is too long or has spaces around it")
	}
	about := details{"provider": provider, "server": wanted.Server, "name": wanted.Name, "with-key": "no"}
	if key != "" {
		sum := sha256.Sum256([]byte(key))
		wanted.KeySum = hex.EncodeToString(sum[:])
		about["with-key"] = "yes"
	}
	return plan{action: actionRemoteOn, about: about, allowed: anybody, run: func(string) error { return s.setRemote(provider, wanted) }}, nil
}

// remoteServer returns the address in the one way in which it is written here, or
// nothing when it isn't one.
func remoteServer(text string) string {
	u, err := url.Parse(text)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || strings.HasSuffix(u.Hostname(), ".") || u.User != nil || u.Opaque != "" || strings.ContainsAny(text, "?#") || strings.Trim(u.Path, "/") != "" {
		return ""
	}
	return "https://" + strings.ToLower(strings.TrimSuffix(u.Host, ":443"))
}

// setRemote leaves at most one provider on. After a power cut in the middle, all are
// off, and the admin does it again.
func (s *Server) setRemote(provider string, wanted remoteApproval) error {
	folder := filepath.Join(s.dir, remoteDir)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return internal(err)
	}
	for _, p := range remoteProviders {
		if err := release.Remove(filepath.Join(folder, p)); err != nil {
			return internal(err)
		}
	}
	if provider != "" {
		wanted.ID = rand.Text()
		text, err := json.Marshal(wanted)
		if err != nil {
			return internal(err)
		}
		if err := release.WriteFile(filepath.Join(folder, provider), append(text, '\n'), 0o600); err != nil {
			return internal(err)
		}
	}
	// acasa-hostd may not start units, so systemd watches this file.
	if err := os.WriteFile(filepath.Join(s.dir, remoteAsk), []byte(time.Now().Format(time.RFC3339Nano)+"\n"), 0o600); err != nil {
		return internal(err)
	}
	return nil
}
