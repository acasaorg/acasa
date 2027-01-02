package provider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// RegisterDirectPeer resolves a direct tsnet HTTP peer via WhoIs, enforces
// forwarding-header disqualification, Dangers 1, 6, and 7, mints an opaque peer
// ref only for eligible callers, and prepares forwarded HTTP headers using
// remoteaccess.GatewayToken.
func (p *Provider) RegisterDirectPeer(ctx context.Context, pubID string, remoteAddr netip.AddrPort, headers http.Header) (string, error) {
	if !remoteAddr.IsValid() {
		return "", errors.New("invalid remote address")
	}
	gen, err := p.checkPubForHTTP(pubID, false)
	if err != nil {
		return "", err
	}
	// If the incoming request already carries forwarding headers, it gets no identity.
	if hasForwardingHeaders(headers) {
		return p.forwardWithoutIdentity(headers)
	}
	who, err := p.backend.WhoIs(ctx, pubID, remoteAddr)
	if err != nil {
		return "", err
	}
	return p.recordVerifiedPeer(pubID, gen, who, remoteAddr, headers)
}

// RegisterServicePeer enforces Danger 5 for Tailscale Services: asks WhoIs
// about both the PROXY-protocol sender address and the local connection peer
// address, issuing an identity only if both name the exact same valid NodeID,
// UserID, ControlURL, and untagged non-subnet/non-Funnel device.
// If forwarding headers are present or double-WhoIs disagrees, headers are still
// stripped and forwarded with empty peerRef (no identity).
func (p *Provider) RegisterServicePeer(ctx context.Context, pubID string, proxySender, localConnAddr netip.AddrPort, headers http.Header) (string, error) {
	if !proxySender.IsValid() || !localConnAddr.IsValid() {
		return "", errors.New("invalid service peer address")
	}
	gen, err := p.checkPubForHTTP(pubID, true)
	if err != nil {
		return "", err
	}
	if hasForwardingHeaders(headers) {
		return p.forwardWithoutIdentity(headers)
	}
	whoProxy, err := p.backend.WhoIs(ctx, pubID, proxySender)
	if err != nil {
		return "", err
	}
	// ListenService registers a loopback ProxyMapper entry for localConnAddr,
	// whose IP is never in who.Node.Addresses. Prefer WhoIsLocal so loopback
	// lookups don't trip subnet-router rejection while proxySender still enforces it.
	var whoLocal WhoIsInfo
	if lw, ok := p.backend.(interface {
		WhoIsLocal(context.Context, string, netip.AddrPort) (WhoIsInfo, error)
	}); ok {
		whoLocal, err = lw.WhoIsLocal(ctx, pubID, localConnAddr)
	} else {
		whoLocal, err = p.backend.WhoIs(ctx, pubID, localConnAddr)
	}
	if err != nil {
		return "", err
	}

	// Danger 5: both WhoIs lookups must agree on non-empty/non-zero NodeID, UserID, and ControlURL.
	pNode := strings.TrimSpace(whoProxy.NodeID)
	lNode := strings.TrimSpace(whoLocal.NodeID)
	pCtrl, errP := canonicalControlURL(whoProxy.ControlURL, p.allowLoopbackForMode())
	lCtrl, errL := canonicalControlURL(whoLocal.ControlURL, p.allowLoopbackForMode())
	if pNode == "" || zeroIDRe.MatchString(pNode) || pNode != lNode ||
		strings.TrimSpace(whoProxy.UserID) != strings.TrimSpace(whoLocal.UserID) ||
		strings.TrimSpace(whoProxy.LoginName) != strings.TrimSpace(whoLocal.LoginName) ||
		errP != nil || errL != nil || pCtrl != lCtrl {
		_, _ = p.forwardWithoutIdentity(headers)
		return "", errors.New("tailscale service double-WhoIs device mismatch")
	}

	merged := whoProxy
	merged.ControlURL = pCtrl
	if len(whoLocal.Tags) > 0 {
		merged.Tags = append(slices.Clone(merged.Tags), whoLocal.Tags...)
	}
	merged.ViaSubnetRouter = merged.ViaSubnetRouter || whoLocal.ViaSubnetRouter
	merged.IsFunnel = merged.IsFunnel || whoLocal.IsFunnel
	return p.recordVerifiedPeer(pubID, gen, merged, proxySender, headers)
}

func (p *Provider) checkPubForHTTP(pubID string, requireService bool) (uint64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pub, ok := p.pubs[pubID]
	if !ok {
		return 0, errors.New("unknown publication")
	}
	if pub.protocol != v1alpha1.Protocol_PROTOCOL_HTTP {
		return 0, errors.New("TCP publications do not carry HTTP identity")
	}
	if requireService && (p.mode != ModeTailscale || pub.placement != PlacementService) {
		return 0, errors.New("publication is not a Tailscale Service")
	}
	return pub.gen, nil
}

func (p *Provider) forwardWithoutIdentity(headers http.Header) (string, error) {
	if headers != nil {
		if err := p.gatewayToken.ForwardHeaders(headers, ""); err != nil {
			return "", err
		}
	}
	return "", nil
}

func (p *Provider) recordVerifiedPeer(pubID string, expectedGen uint64, who WhoIsInfo, remoteAddr netip.AddrPort, headers http.Header) (string, error) {
	if headers != nil && !p.gatewayToken.Has() {
		return "", errors.New("no gateway token is set")
	}

	// Pre-validate eligibility before allocating a peerRef so disqualified callers
	// (tagged devices, Funnel, subnet routers) consume zero map entries.
	p.mu.Lock()
	pub, ok := p.pubs[pubID]
	if !ok || pub.gen != expectedGen || pub.protocol != v1alpha1.Protocol_PROTOCOL_HTTP {
		p.mu.Unlock()
		return "", errors.New("publication changed during WhoIs")
	}
	eligible := p.whoIsEligibleLocked(pub, who)
	p.mu.Unlock()

	if !eligible {
		return p.forwardWithoutIdentity(headers)
	}

	refBytes := make([]byte, 16)
	if _, err := rand.Read(refBytes); err != nil {
		return "", err
	}
	peerRef := hex.EncodeToString(refBytes)

	if headers != nil {
		if err := p.gatewayToken.ForwardHeaders(headers, peerRef); err != nil {
			return "", err
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	pubNow, stillOK := p.pubs[pubID]
	if !stillOK || pubNow.gen != expectedGen {
		return "", errors.New("publication changed before recording peerRef")
	}
	if p.peerRefs[pubID] == nil {
		p.peerRefs[pubID] = make(map[string]peerRecord)
	}
	// Evict only the single oldest entry when at capacity (never wipe all active peers).
	if len(p.peerRefs[pubID]) >= maxPeerRefsPerPub {
		evictOldestPeerRef(p.peerRefs[pubID])
	}
	p.peerSeq++
	p.peerRefs[pubID][peerRef] = peerRecord{info: who, remoteAddr: remoteAddr, seq: p.peerSeq}
	return peerRef, nil
}

func evictOldestPeerRef(m map[string]peerRecord) {
	var (
		oldestKey string
		oldestSeq uint64
		first     = true
	)
	for k, v := range m {
		if first || v.seq < oldestSeq {
			oldestKey = k
			oldestSeq = v.seq
			first = false
		}
	}
	if !first {
		delete(m, oldestKey)
	}
}

// IdentifyPeer resolves an opaque peer_ref minted for publication_id, live
// re-checking WhoIs so removed or newly tagged peers immediately lose identity,
// and strictly enforcing Dangers 1, 6, and 7 (fail-closed on every check).
func (p *Provider) IdentifyPeer(ctx context.Context, req *v1alpha1.IdentifyPeerRequest) (*v1alpha1.IdentifyPeerResponse, error) {
	none := &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}

	p.mu.Lock()
	pub, ok := p.pubs[req.GetPublicationId()]
	if !ok || p.state != v1alpha1.State_STATE_READY || pub.state != v1alpha1.State_STATE_READY || pub.protocol != v1alpha1.Protocol_PROTOCOL_HTTP {
		p.mu.Unlock()
		return none, nil
	}
	gen := pub.gen
	rec, ok := p.peerRefs[req.GetPublicationId()][req.GetPeerRef()]
	if !ok || !p.whoIsEligibleLocked(pub, rec.info) {
		p.mu.Unlock()
		return none, nil
	}
	p.mu.Unlock()

	info := rec.info
	if rec.remoteAddr.IsValid() {
		live, err := p.backend.WhoIs(ctx, req.GetPublicationId(), rec.remoteAddr)
		if err != nil {
			// Fail closed: peer could not be re-verified (e.g. removed from network).
			return none, nil //nolint:nilerr // contract returns IDENTITY_KIND_NONE on unverifiable peer
		}
		if strings.TrimSpace(live.NodeID) != strings.TrimSpace(rec.info.NodeID) ||
			strings.TrimSpace(live.UserID) != strings.TrimSpace(rec.info.UserID) ||
			strings.TrimSpace(live.LoginName) != strings.TrimSpace(rec.info.LoginName) {
			return none, nil
		}
		info = live
	}

	p.mu.Lock()
	pubNow, stillOK := p.pubs[req.GetPublicationId()]
	if !stillOK || pubNow.gen != gen || p.state != v1alpha1.State_STATE_READY || !p.whoIsEligibleLocked(pubNow, info) {
		p.mu.Unlock()
		return none, nil
	}
	realm := p.realm
	p.mu.Unlock()

	uid := strings.TrimSpace(info.UserID)
	mustMatch := ""
	if p.mode == ModeHeadscale {
		mustMatch = strings.TrimSpace(info.LoginName)
	}

	return &v1alpha1.IdentifyPeerResponse{
		Kind:        v1alpha1.IdentityKind_IDENTITY_KIND_USER,
		Subject:     uid,
		DisplayName: strings.TrimSpace(info.DisplayName),
		Email:       strings.TrimSpace(info.Email),
		Realm:       realm,
		MustMatch:   mustMatch,
		Device:      strings.TrimSpace(info.NodeID),
	}, nil
}

func (p *Provider) whoIsEligibleLocked(pub *pubEntry, info WhoIsInfo) bool {
	if p.state != v1alpha1.State_STATE_READY || pub.state != v1alpha1.State_STATE_READY || p.realm == "" || p.controlURL == "" {
		return false
	}
	// Dangers 1 and 6: app node and peer WhoIs must both report the exact same control server as acasa's main node.
	if pub.controlURL == "" || pub.controlURL != p.controlURL {
		return false
	}
	if p.mode == ModeTailscale && p.controlURL != p.expectedTailscaleControlURL() {
		return false
	}
	if p.mode == ModeHeadscale {
		if p.serverPubKey == "" || pub.serverPubKey == "" || pub.serverPubKey != p.serverPubKey {
			return false
		}
	}
	whoCtrl, err := canonicalControlURL(info.ControlURL, p.allowLoopbackForMode())
	if err != nil || whoCtrl != p.controlURL {
		return false
	}
	// Danger 7: tagged devices never get an identity.
	if len(info.Tags) > 0 {
		return false
	}
	if info.ViaSubnetRouter || info.IsFunnel {
		return false
	}
	uid := strings.TrimSpace(info.UserID)
	if uid == "" || zeroIDRe.MatchString(uid) || strings.ContainsAny(uid, "@\uff20\ufe6b") {
		return false
	}
	if email := strings.TrimSpace(info.Email); email != "" && strings.EqualFold(uid, email) {
		return false
	}
	if name := strings.TrimSpace(info.DisplayName); name != "" && strings.EqualFold(uid, name) {
		return false
	}
	if p.mode == ModeHeadscale && strings.TrimSpace(info.LoginName) == "" {
		return false
	}
	return true
}

func computeRealm(mode Mode, controlURL, serverPubKey, nodeID string) string {
	if mode == ModeTailscale {
		return "tailscale"
	}
	pubKey := strings.TrimSpace(serverPubKey)
	nid := strings.TrimSpace(nodeID)
	if controlURL == "" || pubKey == "" || nid == "" || zeroIDRe.MatchString(nid) {
		return ""
	}
	return "hs|" + controlURL + "|" + pubKey + "|" + nid
}

// hasForwardingHeaders checks whether h already carries any proxy/forwarding
// header (matching underscores as hyphens, e.g. X_Forwarded_For). Per
// docs/architecture/network-identity.md, a Tailscale request carrying
// forwarding headers gets no identity.
func hasForwardingHeaders(h http.Header) bool {
	for k, vals := range h {
		if len(vals) == 0 {
			continue
		}
		if remoteaccess.IsVisitorAddressHeader(k) || strings.EqualFold(k, "via") {
			return true
		}
	}
	return false
}
