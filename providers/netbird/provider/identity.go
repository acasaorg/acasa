package provider

import (
	"container/list"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/netip"
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const maxPeerRefsPerPub = 4096

var zeroIDRe = regexp.MustCompile(`^(?:[+-]?0+|0[xX]0+|\{?0{8}-0{4}-0{4}-0{4}-0{12}\}?|0{32})$`)

type peerRecord struct {
	pubGen     uint64
	audience   v1alpha1.Audience
	callerAddr netip.Addr
	elem       *list.Element
}

type peerStore struct {
	records map[string]*peerRecord
	order   *list.List
}

func newPeerStore() *peerStore {
	return &peerStore{
		records: make(map[string]*peerRecord),
		order:   list.New(),
	}
}

func (s *peerStore) add(ref string, rec peerRecord) {
	if existing, ok := s.records[ref]; ok {
		s.order.Remove(existing.elem)
		delete(s.records, ref)
	}
	for len(s.records) >= maxPeerRefsPerPub {
		oldest := s.order.Front()
		if oldest == nil {
			break
		}
		s.order.Remove(oldest)
		if key, ok := oldest.Value.(string); ok {
			delete(s.records, key)
		}
	}
	rec.elem = s.order.PushBack(ref)
	cp := rec
	s.records[ref] = &cp
}

func (s *peerStore) get(ref string) (peerRecord, bool) {
	if s == nil {
		return peerRecord{}, false
	}
	rec, ok := s.records[ref]
	if !ok {
		return peerRecord{}, false
	}
	return *rec, true
}

// RegisterForwardedRequest mints an opaque peer reference bound strictly to
// pubID's current generation, audience, and the caller's NetBird overlay IP,
// strips all untrusted visitor/proxy headers, attaches the gateway token, and
// stores the reference in FIFO-bounded memory.
func (p *Provider) RegisterForwardedRequest(pubID string, callerAddr netip.Addr, headers http.Header) (string, error) {
	if headers == nil {
		return "", errors.New("headers required")
	}
	if callerAddr.IsValid() {
		callerAddr = callerAddr.Unmap()
	}

	p.mu.Lock()
	pub, ok := p.pubs[pubID]
	if !ok || p.state != v1alpha1.State_STATE_READY || pub.state != v1alpha1.State_STATE_READY {
		p.mu.Unlock()
		remoteaccess.StripForwardHeaders(headers)
		return "", errors.New("publication is not ready")
	}
	if pub.protocol != v1alpha1.Protocol_PROTOCOL_HTTP {
		p.mu.Unlock()
		remoteaccess.StripForwardHeaders(headers)
		return "", errors.New("TCP publications do not carry HTTP identity")
	}
	expectedGen := pub.gen
	rec := peerRecord{
		pubGen:     expectedGen,
		audience:   pub.audience,
		callerAddr: callerAddr,
	}
	p.mu.Unlock()

	refBytes := make([]byte, 16)
	if _, err := rand.Read(refBytes); err != nil {
		remoteaccess.StripForwardHeaders(headers)
		return "", err
	}
	peerRef := hex.EncodeToString(refBytes)

	// Strip all untrusted visitor headers and stamp gateway token + peer ref
	// BEFORE recording the ref. Refuses forwarding if gateway token is unset.
	if err := p.gatewayToken.ForwardHeaders(headers, peerRef); err != nil {
		remoteaccess.StripForwardHeaders(headers)
		return "", err
	}

	p.mu.Lock()
	cur, ok := p.pubs[pubID]
	if !ok || p.state != v1alpha1.State_STATE_READY || cur.state != v1alpha1.State_STATE_READY || cur.gen != expectedGen || cur.protocol != v1alpha1.Protocol_PROTOCOL_HTTP {
		p.mu.Unlock()
		remoteaccess.StripForwardHeaders(headers)
		return "", errors.New("publication changed while registering request")
	}
	store := p.peerRefs[pubID]
	if store == nil {
		store = newPeerStore()
		p.peerRefs[pubID] = store
	}
	store.add(peerRef, rec)
	p.mu.Unlock()

	return peerRef, nil
}

// IdentifyPeer verifies the caller LIVE on every invocation (zero cache),
// enforcing Dangers 1, 3, 8, and 9:
//   - AUDIENCE_INTERNET (Expose) publications never sign anybody in (NONE).
//   - Without an API token, uses our own NetBird connection's live
//     PeerIdentityForIP to return IDENTITY_KIND_DEVICE (device public key).
//   - With a read-only API token, queries the NetBird management API LIVE for
//     an exact single IP match, checks full name/FQDN against our own
//     connection, refuses routing peers (Danger 8), and returns:
//   - IDENTITY_KIND_NONE on any API error, expired token, routing peer,
//     disconnected/unapproved/expired peer, or blocked/service user (never
//     falling back to DEVICE_KEY — Danger 9);
//   - IDENTITY_KIND_DEVICE if nobody enrolled the peer (empty user_id) or
//     if self-hosted without confirm_immutable_user_ids (Danger 3);
//   - IDENTITY_KIND_NAME_ONLY if user_id contains '@' or matches email/name
//     (NFKC case-folded, Danger 3);
//   - IDENTITY_KIND_USER otherwise, scoped to Realm (Danger 1).
func (p *Provider) IdentifyPeer(ctx context.Context, req *v1alpha1.IdentifyPeerRequest) (*v1alpha1.IdentifyPeerResponse, error) {
	none := &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}

	pubID := req.GetPublicationId()
	peerRef := req.GetPeerRef()

	p.mu.Lock()
	if p.state != v1alpha1.State_STATE_READY {
		p.mu.Unlock()
		return none, nil
	}
	pub, ok := p.pubs[pubID]
	if !ok || pub.state != v1alpha1.State_STATE_READY || pub.protocol != v1alpha1.Protocol_PROTOCOL_HTTP {
		p.mu.Unlock()
		return none, nil
	}
	rec, ok := p.peerRefs[pubID].get(peerRef)
	realm := p.realm
	mgmtURL := p.managementURL
	apiURL := p.apiURL
	var apiToken string
	if p.apiToken != nil {
		apiToken = p.apiToken()
	}
	confirmImmutable := p.confirmImmutableUserIDs
	pubMgmt := pub.managementURL
	curAud := pub.audience
	curGen := pub.gen
	p.mu.Unlock()

	if !ok || realm == "" || mgmtURL == "" {
		return none, nil
	}
	if rec.pubGen != curGen || rec.audience != curAud {
		return none, nil
	}
	// Internet publications (Expose) NEVER sign anybody in.
	if curAud != v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK {
		return none, nil
	}
	// Danger 1: App peer must be connected to the same management server as acasa's main peer.
	if pubMgmt != "" && pubMgmt != mgmtURL {
		return none, nil
	}
	if !validPeerAddr(rec.callerAddr, p.allowLoopbackPeers) {
		return none, nil
	}

	// Danger 9: Take key and FQDN live from our own NetBird peer connection.
	connPeer, ok := p.backend.PeerIdentityForIP(pubID, rec.callerAddr)
	if !ok || strings.TrimSpace(connPeer.PubKey) == "" {
		return none, nil
	}
	connKey := strings.TrimSpace(connPeer.PubKey)
	connFQDN := trimFQDN(connPeer.FQDN)

	// Mode A: No API token configured -> return live device public key.
	if apiToken == "" {
		if !p.stillValidForIdentify(pubID, peerRef, realm, curGen) {
			return none, nil
		}
		return &v1alpha1.IdentifyPeerResponse{
			Kind:        v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE,
			Subject:     connKey,
			DisplayName: connFQDN,
			Realm:       realm,
		}, nil
	}

	// Mode B: Read-only API token configured -> LIVE API verification (Danger 9).
	// Any API error or expired token returns NONE (never falling back to DEVICE_KEY).
	ver, err := p.api.VerifyPeerByIP(ctx, apiURL, apiToken, rec.callerAddr)
	if err != nil {
		return none, nil //nolint:nilerr // Danger 9: API error means no identity
	}

	// Re-check provider/publication state and live tunnel peer after network call (TOCTOU guard).
	if !p.stillValidForIdentify(pubID, peerRef, realm, curGen) {
		return none, nil
	}
	afterPeer, ok := p.backend.PeerIdentityForIP(pubID, rec.callerAddr)
	if !ok || strings.TrimSpace(afterPeer.PubKey) != connKey {
		return none, nil
	}

	// Danger 8 & 9: Peer must be active, not expired, not awaiting approval,
	// not a routing peer, and its full name must match our connection's FQDN.
	if !ver.Connected || ver.LoginExpired || ver.ApprovalRequired || ver.IsRoutingPeer {
		return none, nil
	}
	if !fqdnMatchesPeer(connFQDN, ver.Name, ver.DNSLabel) {
		return none, nil
	}

	// If nobody enrolled the device (setup-key peer), identify by device key.
	uid := strings.TrimSpace(ver.UserID)
	if uid == "" {
		return &v1alpha1.IdentifyPeerResponse{
			Kind:        v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE,
			Subject:     connKey,
			DisplayName: connFQDN,
			Realm:       realm,
		}, nil
	}

	// Danger 3: On a self-hosted NetBird server, require explicit admin
	// confirmation that the IdP uses immutable sub/oid before trusting user_id.
	if !isNetBirdCloudURL(mgmtURL) && !confirmImmutable {
		return &v1alpha1.IdentifyPeerResponse{
			Kind:        v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE,
			Subject:     connKey,
			DisplayName: connFQDN,
			Realm:       realm,
		}, nil
	}

	// User must exist in NetBird, be active (not blocked/pending), and not a service user.
	if !ver.UserFound || ver.UserBlocked || ver.UserPending || ver.UserIsService {
		return none, nil
	}

	// Danger 3: Empty/zero ID is no identity; an ID containing '@' or equal to
	// the user's email or name (NFKC normalized) never counts as permanent.
	uidNorm := norm.NFKC.String(uid)
	if uidNorm == "" || zeroIDRe.MatchString(uidNorm) {
		return none, nil
	}
	if strings.Contains(uidNorm, "@") ||
		sameFoldNFKC(uidNorm, ver.UserEmail) ||
		sameFoldNFKC(uidNorm, ver.UserName) {
		return nameOnlyOrNone(ver.UserName, ver.UserEmail), nil
	}

	return &v1alpha1.IdentifyPeerResponse{
		Kind:        v1alpha1.IdentityKind_IDENTITY_KIND_USER,
		Subject:     uid,
		DisplayName: ver.UserName,
		Email:       ver.UserEmail,
		Realm:       realm,
	}, nil
}

func (p *Provider) stillValidForIdentify(pubID, peerRef, realm string, expectedGen uint64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state != v1alpha1.State_STATE_READY || p.realm != realm {
		return false
	}
	cur, ok := p.pubs[pubID]
	if !ok || cur.state != v1alpha1.State_STATE_READY ||
		cur.protocol != v1alpha1.Protocol_PROTOCOL_HTTP ||
		cur.audience != v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK ||
		cur.gen != expectedGen {
		return false
	}
	_, refExists := p.peerRefs[pubID].get(peerRef)
	return refExists
}

func trimFQDN(s string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
}

// fqdnMatchesPeer enforces Danger 9 by verifying the API peer's full name /
// DNS label matches the FQDN observed on our own NetBird connection.
func fqdnMatchesPeer(connFQDN, apiName, apiDNSLabel string) bool {
	if connFQDN == "" {
		return false
	}
	name := trimFQDN(apiName)
	label := trimFQDN(apiDNSLabel)
	if name == "" && label == "" {
		return false
	}
	firstLabel, _, _ := strings.Cut(connFQDN, ".")
	if name != "" {
		if strings.Contains(name, ".") {
			if name != connFQDN {
				return false
			}
		} else if name != firstLabel {
			return false
		}
	}
	if label != "" {
		if strings.Contains(label, ".") {
			if label != connFQDN {
				return false
			}
		} else if label != firstLabel {
			return false
		}
	}
	return true
}

func validPeerAddr(addr netip.Addr, allowLoopback bool) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() || addr.IsMulticast() || addr.Zone() != "" {
		return false
	}
	if !allowLoopback && addr.IsLoopback() {
		return false
	}
	return true
}

func sameFoldNFKC(normUID, other string) bool {
	o := norm.NFKC.String(strings.TrimSpace(other))
	if o == "" {
		return false
	}
	return strings.EqualFold(normUID, o)
}

func nameOnlyOrNone(displayName, email string) *v1alpha1.IdentifyPeerResponse {
	if displayName != "" || email != "" {
		return &v1alpha1.IdentifyPeerResponse{
			Kind:        v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY,
			DisplayName: displayName,
			Email:       email,
		}
	}
	return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}
}
