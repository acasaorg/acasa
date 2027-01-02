package provider

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"tailscale.com/tsnet"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// Publish exposes one private HTTP or TCP app, choosing placement strictly by
// docs/architecture/remote-access.md:
//   - Tailscale with shared_outside=true: always PlacementDedicatedNode (never a Service).
//   - Tailscale household (shared_outside=false): PlacementService if opt-in use_services=true, else PlacementMainNode.
//   - Headscale household (shared_outside=false): PlacementMainNode; outside: PlacementDedicatedNode.
//
// HTTP apps on PlacementMainNode share their host name, so browsers share their
// cookies, as at home. The gateway of acasad seals the cookies of each app
// (docs/architecture/apps.md#cookies).
//
// Invalidates all previously issued peer refs before calling the backend so
// even a partial or failed update never leaves stale peer refs active.
func (p *Provider) Publish(ctx context.Context, req *v1alpha1.PublishRequest) (*v1alpha1.PublishResponse, error) {
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "publication id must not be empty")
	}
	if req.GetAudience() != v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK {
		return nil, status.Error(codes.InvalidArgument, "only private_network audience is supported")
	}
	if req.GetProtocol() != v1alpha1.Protocol_PROTOCOL_HTTP && req.GetProtocol() != v1alpha1.Protocol_PROTOCOL_TCP {
		return nil, status.Error(codes.InvalidArgument, "unsupported protocol")
	}
	if req.GetPort() > 65535 {
		return nil, status.Error(codes.InvalidArgument, "port out of range")
	}
	if p.mode == ModeHeadscale && req.GetSharedOutside() {
		return nil, status.Error(codes.InvalidArgument, "headscale does not support sharing with another network")
	}
	// It would need a node of its own, and its page to sign in would let somebody who has
	// taken over acasad use their own account. The approval is only for the main node.
	if p.approval != nil && req.GetSharedOutside() {
		return nil, status.Error(codes.PermissionDenied, "no admin has approved a node for one app")
	}
	name := strings.TrimSpace(strings.ToLower(req.GetName()))
	if name == "" || !hostnameRe.MatchString(name) {
		return nil, status.Error(codes.InvalidArgument, "invalid publication name")
	}

	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}

	p.mu.Lock()
	placement := p.choosePlacementLocked(req.GetSharedOutside())
	effectivePort := p.effectivePort(req.GetProtocol(), req.GetPort())
	if err := p.checkMainNodeConflictLocked(req.GetId(), placement, name, effectivePort); err != nil {
		p.mu.Unlock()
		return nil, err
	}

	// Immediately forget any old peer refs and bump generation before updating the backend.
	delete(p.peerRefs, req.GetId())
	var oldRunner *pubRunner
	p.pubGen++
	gen := p.pubGen
	if existing, ok := p.pubs[req.GetId()]; ok {
		oldRunner = existing.runner
		existing.runner = nil
		existing.gen = gen
	}
	entry := &pubEntry{
		id:            req.GetId(),
		gen:           gen,
		name:          name,
		protocol:      req.GetProtocol(),
		port:          req.GetPort(),
		target:        req.GetTarget(),
		audience:      req.GetAudience(),
		sharedOutside: req.GetSharedOutside(),
		placement:     placement,
		state:         v1alpha1.State_STATE_WORKING,
	}
	p.pubs[req.GetId()] = entry
	connected := p.state == v1alpha1.State_STATE_READY
	p.notifyLocked()
	p.mu.Unlock()

	if oldRunner != nil {
		oldRunner.stop()
	}

	// Before Connect reaches STATE_READY, keep publications stopped (no URLs,
	// STATE_OFF) and activate them once Connect completes.
	if !connected {
		p.mu.Lock()
		if cur, stillOK := p.pubs[req.GetId()]; stillOK && cur.gen == gen {
			cur.state = v1alpha1.State_STATE_OFF
			cur.urls = nil
			cur.actionURL = nil
			p.notifyLocked()
		}
		p.mu.Unlock()
		return &v1alpha1.PublishResponse{}, nil
	}

	if err := p.activatePublication(ctx, req.GetId(), gen); err != nil {
		return nil, err
	}
	return &v1alpha1.PublishResponse{}, nil
}

func (p *Provider) activatePublication(ctx context.Context, pubID string, expectedGen uint64) error {
	p.activateMu.Lock()
	defer p.activateMu.Unlock()

	p.mu.Lock()
	pub, ok := p.pubs[pubID]
	if !ok || pub.gen != expectedGen {
		p.mu.Unlock()
		return nil
	}
	gen := pub.gen
	name := pub.name
	placement := pub.placement
	protocol := pub.protocol
	port := pub.port
	target := pub.target
	p.mu.Unlock()

	var (
		st  NodeStatus
		ln  net.Listener
		err error
	)
	if lp, isLive := p.backend.(ListenerProvider); isLive {
		onStatus := func(ns NodeStatus) {
			p.handlePubProgress(pubID, gen, ns)
		}
		st, ln, err = lp.ListenApp(ctx, pubID, name, placement, protocol, port, onStatus)
	} else {
		st, err = p.backend.PublishApp(ctx, pubID, name, placement, protocol, port)
	}
	if err != nil {
		errCode := "publish_failed"
		grpcErr := status.Error(codes.Unavailable, "publish failed")
		if errors.Is(err, tsnet.ErrUntaggedServiceHost) {
			errCode = "untagged_service_host"
			grpcErr = status.Error(codes.FailedPrecondition, "untagged_service_host: Tailscale Services require a tagged node")
		}
		p.mu.Lock()
		if cur, stillOK := p.pubs[pubID]; stillOK && cur.gen == gen {
			cur.state = v1alpha1.State_STATE_FAILED
			cur.errorCode = errCode
			cur.urls = nil
			p.notifyLocked()
		}
		p.mu.Unlock()
		return grpcErr
	}

	var runner *pubRunner
	if ln != nil {
		switch {
		case placement == PlacementService && protocol == v1alpha1.Protocol_PROTOCOL_HTTP:
			runner = p.startServiceHTTPProxy(ln, pubID, target)
		case placement == PlacementService:
			runner = p.startServiceTCPProxy(ln, target)
		case protocol == v1alpha1.Protocol_PROTOCOL_HTTP:
			runner = p.startHTTPProxy(ln, pubID, target)
		default:
			runner = p.startTCPProxy(ln, target)
		}
	}

	pubState := v1alpha1.State_STATE_READY
	if st.NeedsAdmin {
		pubState = v1alpha1.State_STATE_NEEDS_ADMIN
	}
	urls := p.formatPubURLs(st.DNSName, protocol, port)
	pubCtrl, _ := canonicalControlURL(st.ControlURL, p.allowLoopbackForMode())
	pubAction := st.ActionURL

	p.mu.Lock()
	cur, stillOK := p.pubs[pubID]
	if !stillOK || cur.gen != gen {
		p.mu.Unlock()
		if runner != nil {
			runner.stop()
		}
		return nil
	}
	prevRunner := cur.runner
	cur.runner = runner
	cur.state = pubState
	cur.errorCode = ""
	cur.urls = urls
	cur.actionURL = func() string { return pubAction }
	cur.controlURL = pubCtrl
	cur.serverPubKey = strings.TrimSpace(st.ServerPubKey)
	delete(p.peerRefs, pubID)
	p.notifyLocked()
	p.mu.Unlock()

	if prevRunner != nil {
		prevRunner.stop()
	}
	return nil
}

func (p *Provider) handlePubProgress(pubID string, gen uint64, st NodeStatus) {
	actionVal := st.ActionURL
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, ok := p.pubs[pubID]
	if !ok || cur.gen != gen {
		return
	}
	if st.NeedsAdmin {
		cur.state = v1alpha1.State_STATE_NEEDS_ADMIN
		cur.actionURL = func() string { return actionVal }
		p.notifyLocked()
	}
}

// Unpublish invalidates peer refs, closes the proxy listener, tears down the
// backend app node, and notifies WatchStatus.
func (p *Provider) Unpublish(ctx context.Context, req *v1alpha1.UnpublishRequest) (*v1alpha1.UnpublishResponse, error) {
	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}

	p.mu.Lock()
	delete(p.peerRefs, req.GetId())
	var runner *pubRunner
	if existing, ok := p.pubs[req.GetId()]; ok {
		p.pubGen++
		existing.gen = p.pubGen
		runner = existing.runner
		existing.runner = nil
	}
	p.mu.Unlock()

	if runner != nil {
		runner.stop()
	}
	if err := p.backend.UnpublishApp(ctx, req.GetId()); err != nil {
		p.mu.Lock()
		if cur, ok := p.pubs[req.GetId()]; ok {
			cur.state = v1alpha1.State_STATE_FAILED
			cur.errorCode = "unpublish_failed"
			cur.urls = nil
			cur.actionURL = nil
		}
		delete(p.peerRefs, req.GetId())
		p.notifyLocked()
		p.mu.Unlock()
		return nil, status.Error(codes.Unavailable, "unpublish failed")
	}

	p.mu.Lock()
	delete(p.pubs, req.GetId())
	delete(p.peerRefs, req.GetId())
	p.notifyLocked()
	p.mu.Unlock()
	return &v1alpha1.UnpublishResponse{}, nil
}

func (p *Provider) choosePlacementLocked(sharedOutside bool) Placement {
	if sharedOutside {
		// Outside shares always use a dedicated node (never a Service or main node).
		return PlacementDedicatedNode
	}
	if p.mode == ModeTailscale && p.useServices {
		return PlacementService
	}
	return PlacementMainNode
}

func (p *Provider) effectivePort(protocol v1alpha1.Protocol, port uint32) uint32 {
	if port > 0 {
		return port
	}
	if protocol == v1alpha1.Protocol_PROTOCOL_TCP {
		return 8080
	}
	if p.mode == ModeTailscale && !p.allowInsecureTestHTTP {
		return 443
	}
	return 80
}

func (p *Provider) checkMainNodeConflictLocked(pubID string, placement Placement, name string, port uint32) error {
	if placement == PlacementService {
		for id, other := range p.pubs {
			if id != pubID && other.placement == PlacementService && other.name == name {
				return status.Errorf(codes.AlreadyExists, "Tailscale Service name %q is already published", name)
			}
		}
		return nil
	}
	if placement != PlacementMainNode {
		return nil
	}
	for id, other := range p.pubs {
		if id == pubID || other.placement != PlacementMainNode {
			continue
		}
		if p.effectivePort(other.protocol, other.port) == port {
			return status.Errorf(codes.AlreadyExists, "port %d is already used on the main acasa node", port)
		}
	}
	return nil
}

func (p *Provider) formatPubURLs(dnsName string, protocol v1alpha1.Protocol, port uint32) []string {
	dnsName = strings.TrimSuffix(strings.TrimSpace(dnsName), ".")
	if dnsName == "" {
		return nil
	}
	scheme := "http"
	if p.mode == ModeTailscale && !p.allowInsecureTestHTTP {
		scheme = "https"
	}
	if protocol == v1alpha1.Protocol_PROTOCOL_TCP {
		scheme = "tcp"
	}
	effective := p.effectivePort(protocol, port)
	if (scheme == "https" && effective == 443) || (scheme == "http" && effective == 80) {
		return []string{fmt.Sprintf("%s://%s", scheme, dnsName)}
	}
	return []string{fmt.Sprintf("%s://%s:%d", scheme, dnsName, effective)}
}
