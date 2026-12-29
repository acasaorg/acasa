package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	apiTimeout      = 5 * time.Second
	maxAPIRespBytes = 4 << 20 // 4 MiB safety cap on management API responses
)

// PeerVerification holds the live management API lookup for one caller IP
// (Dangers 3, 8, and 9).
type PeerVerification struct {
	PeerID           string
	IP               netip.Addr
	Name             string
	DNSLabel         string
	Connected        bool
	LoginExpired     bool
	ApprovalRequired bool
	IsRoutingPeer    bool
	UserID           string
	UserName         string
	UserEmail        string
	UserFound        bool
	UserBlocked      bool
	UserPending      bool
	UserIsService    bool
}

// ManagementAPI queries the NetBird management REST API live (no stale cache)
// using a read-only API token.
type ManagementAPI interface {
	// VerifyPeerByIP performs a live lookup of the exact peer at callerIP,
	// checks whether it is a routing peer (/api/routes and /api/networks/routers),
	// and if enrolled by a user looks up that user (/api/users).
	// Returns an error on transport/auth failure or if 0 or >1 peers have that exact IP.
	VerifyPeerByIP(ctx context.Context, apiURL, apiToken string, callerIP netip.Addr) (PeerVerification, error)
}

// HTTPManagementAPI implements ManagementAPI against NetBird's REST API.
type HTTPManagementAPI struct {
	Client *http.Client
}

type apiGroupMin struct {
	ID string `json:"id"`
}

type apiPeer struct {
	ID               string        `json:"id"`
	IP               string        `json:"ip"`
	IPv6             *string       `json:"ipv6"`
	Name             string        `json:"name"`
	DNSLabel         string        `json:"dns_label"`
	Connected        bool          `json:"connected"`
	LoginExpired     bool          `json:"login_expired"`
	ApprovalRequired bool          `json:"approval_required"`
	UserID           string        `json:"user_id"`
	Groups           []apiGroupMin `json:"groups"`
}

type apiRoute struct {
	Enabled    bool      `json:"enabled"`
	Peer       *string   `json:"peer"`
	PeerGroups *[]string `json:"peer_groups"`
}

type apiNetworkRouter struct {
	Enabled    bool      `json:"enabled"`
	Peer       *string   `json:"peer"`
	PeerGroups *[]string `json:"peer_groups"`
}

type apiUser struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Email           string `json:"email"`
	IsBlocked       bool   `json:"is_blocked"`
	PendingApproval bool   `json:"pending_approval"`
	IsServiceUser   *bool  `json:"is_service_user"`
}

// VerifyPeerByIP queries /api/peers?ip=<exact>, /api/routes,
// /api/networks/routers, and (when UserId != "") /api/users live on every call.
func (a *HTTPManagementAPI) VerifyPeerByIP(ctx context.Context, apiURL, apiToken string, callerIP netip.Addr) (PeerVerification, error) {
	if !callerIP.IsValid() {
		return PeerVerification{}, errors.New("invalid caller IP")
	}
	callerIP = callerIP.Unmap()
	base := strings.TrimRight(strings.TrimSpace(apiURL), "/")
	if base == "" || strings.TrimSpace(apiToken) == "" {
		return PeerVerification{}, errors.New("missing api url or token")
	}

	var peers []apiPeer
	peerEndpoint := base + "/api/peers?ip=" + url.QueryEscape(callerIP.String())
	if err := a.getJSON(ctx, peerEndpoint, apiToken, &peers); err != nil {
		return PeerVerification{}, err
	}

	// Danger 9: NetBird's /api/peers?ip= matches substrings too. Require
	// EXACTLY ONE peer whose IP or IPv6 equals callerIP.
	var matched *apiPeer
	for i := range peers {
		if peerHasExactIP(&peers[i], callerIP) {
			if matched != nil {
				return PeerVerification{}, errors.New("multiple peers matched exact IP")
			}
			matched = &peers[i]
		}
	}
	if matched == nil {
		return PeerVerification{}, errors.New("no peer matched exact IP")
	}

	groupIDs := make(map[string]struct{}, len(matched.Groups))
	for _, g := range matched.Groups {
		if g.ID != "" {
			groupIDs[g.ID] = struct{}{}
		}
	}

	// Danger 8: Check BOTH /api/routes and /api/networks/routers so a routing
	// peer forwarding traffic for other devices never gets an identity.
	var routes []apiRoute
	if err := a.getJSON(ctx, base+"/api/routes", apiToken, &routes); err != nil {
		return PeerVerification{}, err
	}
	isRouter := false
	for _, r := range routes {
		if !r.Enabled {
			continue
		}
		if matchesRoutingPeer(matched.ID, groupIDs, r.Peer, r.PeerGroups) {
			isRouter = true
			break
		}
	}

	if !isRouter {
		var netRouters []apiNetworkRouter
		if err := a.getJSON(ctx, base+"/api/networks/routers", apiToken, &netRouters); err != nil {
			return PeerVerification{}, err
		}
		for _, nr := range netRouters {
			if !nr.Enabled {
				continue
			}
			if matchesRoutingPeer(matched.ID, groupIDs, nr.Peer, nr.PeerGroups) {
				isRouter = true
				break
			}
		}
	}

	out := PeerVerification{
		PeerID:           strings.TrimSpace(matched.ID),
		IP:               callerIP,
		Name:             strings.TrimSpace(matched.Name),
		DNSLabel:         strings.TrimSpace(matched.DNSLabel),
		Connected:        matched.Connected,
		LoginExpired:     matched.LoginExpired,
		ApprovalRequired: matched.ApprovalRequired,
		IsRoutingPeer:    isRouter,
		UserID:           strings.TrimSpace(matched.UserID),
	}

	if out.UserID != "" && !out.IsRoutingPeer {
		var users []apiUser
		if err := a.getJSON(ctx, base+"/api/users", apiToken, &users); err != nil {
			return PeerVerification{}, err
		}
		for _, u := range users {
			if strings.TrimSpace(u.ID) == out.UserID {
				out.UserFound = true
				out.UserName = strings.TrimSpace(u.Name)
				out.UserEmail = strings.TrimSpace(u.Email)
				out.UserBlocked = u.IsBlocked
				out.UserPending = u.PendingApproval
				if u.IsServiceUser != nil && *u.IsServiceUser {
					out.UserIsService = true
				}
				break
			}
		}
	}

	return out, nil
}

func (a *HTTPManagementAPI) getJSON(ctx context.Context, endpoint, apiToken string, dst any) error {
	reqCtx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Token "+apiToken)
	req.Header.Set("Accept", "application/json")

	client := a.Client
	if client == nil {
		client = &http.Client{Timeout: apiTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("netbird API status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIRespBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxAPIRespBytes {
		return errors.New("netbird API response too large")
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("decode netbird API response: %w", err)
	}
	return nil
}

func peerHasExactIP(p *apiPeer, want netip.Addr) bool {
	if p == nil {
		return false
	}
	if addr, err := netip.ParseAddr(strings.TrimSpace(p.IP)); err == nil && addr.Unmap() == want {
		return true
	}
	if p.IPv6 != nil {
		if addr, err := netip.ParseAddr(strings.TrimSpace(*p.IPv6)); err == nil && addr.Unmap() == want {
			return true
		}
	}
	return false
}

func matchesRoutingPeer(peerID string, groupIDs map[string]struct{}, routePeer *string, routePeerGroups *[]string) bool {
	if routePeer != nil && strings.TrimSpace(*routePeer) == peerID && peerID != "" {
		return true
	}
	if routePeerGroups != nil {
		for _, gid := range *routePeerGroups {
			if _, ok := groupIDs[strings.TrimSpace(gid)]; ok {
				return true
			}
		}
	}
	return false
}
