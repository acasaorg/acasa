package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// Connect validates settings synchronously, sets state to STATE_WORKING, and
// returns immediately. Connection progress, sign-in links (STATE_NEEDS_ADMIN),
// errors (STATE_FAILED), and STATE_READY arrive through WatchStatus.
//
// In ModeTailscale, TS_CONTROL_URL is ignored because the control server URL is
// explicitly pinned in code and verified against the running node (Danger 6).
func (p *Provider) Connect(ctx context.Context, req *v1alpha1.ConnectRequest) (*v1alpha1.ConnectResponse, error) {
	var (
		controlURL    string
		hostname      string
		authKey       string
		useServices   bool
		advertiseTags []string
	)

	if p.mode == ModeTailscale {
		var s tailscaleConnectSettings
		if err := decodeSettingsJSON(req.GetSettings(), &s, !p.allowUnknownSettings); err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		for _, tag := range s.AdvertiseTags {
			if !tagRe.MatchString(tag) {
				return nil, status.Errorf(codes.InvalidArgument, "invalid tag %q", tag)
			}
		}
		// Danger 6: always pin Tailscale's control URL in code, ignoring TS_CONTROL_URL.
		controlURL = p.expectedTailscaleControlURL()
		hostname = s.Hostname
		authKey = s.AuthKey
		useServices = s.UseServices
		advertiseTags = s.AdvertiseTags
	} else {
		var s headscaleConnectSettings
		if err := decodeSettingsJSON(req.GetSettings(), &s, !p.allowUnknownSettings); err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		rawCtrl := strings.TrimSpace(s.ControlURL)
		if rawCtrl == "" {
			rawCtrl = p.defaultHeadscaleURL
		}
		cu, err := validateHeadscaleControlURL(rawCtrl, p.allowLoopbackHTTP)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		controlURL = cu
		hostname = s.Hostname
		authKey = s.AuthKey
	}

	hostname = strings.TrimSpace(strings.ToLower(hostname))
	if hostname == "" {
		hostname = "acasa"
	}
	if !hostnameRe.MatchString(hostname) {
		return nil, status.Error(codes.InvalidArgument, "invalid hostname")
	}

	node, ok := p.backend.(interface{ Joined() bool })
	if err := p.approval.allows(controlURL, hostname, authKey, ok && node.Joined()); err != nil {
		return nil, err
	}

	p.lifecycleMu.Lock()
	if err := ctx.Err(); err != nil {
		p.lifecycleMu.Unlock()
		return nil, status.FromContextError(err).Err()
	}

	detectedHost := DetectExistingTailscaled(p.hostSockets)
	if detectedHost {
		p.logNotice("detected an existing tailscaled daemon on this host; running an isolated acasa node beside it")
	}

	// Cancel any prior in-flight connect attempt and stop active publication runners.
	p.mu.Lock()
	prevCancel := p.connectCancel
	prevDone := p.connectDone
	p.connectGen++
	gen := p.connectGen
	connCtx, cancel := context.WithCancel(context.WithoutCancel(ctx)) //nolint:gosec // async Connect intentionally outlives the RPC request; canceled by Disconnect or Close
	done := make(chan struct{})
	p.connectCancel = cancel
	p.connectDone = done
	p.existingTailscaled = detectedHost
	p.useServices = useServices
	var runners []*pubRunner
	for _, pub := range p.pubs {
		if pub.runner != nil {
			runners = append(runners, pub.runner)
			pub.runner = nil
		}
		pub.state = v1alpha1.State_STATE_WORKING
		pub.urls = nil
		pub.actionURL = nil
		pub.errorCode = ""
	}
	p.resetConnectionLocked(v1alpha1.State_STATE_WORKING, "")
	p.mu.Unlock()
	p.lifecycleMu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	if prevDone != nil {
		<-prevDone
	}
	for _, r := range runners {
		r.stop()
	}

	go p.runConnect(connCtx, done, gen, controlURL, hostname, authKey, advertiseTags, detectedHost) //nolint:gosec // connCtx is canceled by Disconnect/Close
	return &v1alpha1.ConnectResponse{}, nil
}

func (p *Provider) runConnect(ctx context.Context, done chan struct{}, gen uint64, controlURL, hostname, authKey string, advertiseTags []string, detectedHost bool) {
	defer close(done)

	onStatus := func(st NodeStatus) {
		p.handleConnectProgress(gen, controlURL, detectedHost, st)
	}

	var (
		st  NodeStatus
		err error
	)
	if tc, ok := p.backend.(TaggedConnector); ok && len(advertiseTags) > 0 {
		st, err = tc.ConnectMainWithTags(ctx, controlURL, hostname, authKey, advertiseTags, onStatus)
	} else if ac, ok := p.backend.(AsyncConnector); ok {
		st, err = ac.ConnectMainAsync(ctx, controlURL, hostname, authKey, onStatus)
	} else {
		st, err = p.backend.ConnectMain(ctx, controlURL, hostname, authKey)
	}
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		p.mu.Lock()
		if p.connectGen == gen {
			p.existingTailscaled = detectedHost
			p.resetConnectionLocked(v1alpha1.State_STATE_FAILED, "connect_failed")
		}
		p.mu.Unlock()
		return
	}

	if !p.nodeIsIn(ctx, gen, controlURL, detectedHost, st) {
		return
	}
	node, ok := p.backend.(Rejoiner)
	for ok {
		st, err := node.RejoinMain(ctx, onStatus)
		if err != nil { // also when ctx ends
			select {
			case <-ctx.Done():
				return
			case <-time.After(rejoinAgain):
			}
			continue
		}
		p.closePublications() // the node may have another name and address now
		if !p.nodeIsIn(ctx, gen, controlURL, detectedHost, st) {
			return
		}
	}
}

// rejoinAgain is the time after which the provider watches the node again.
const rejoinAgain = 5 * time.Second

func (p *Provider) closePublications() {
	var runners []*pubRunner
	p.mu.Lock()
	for _, pub := range p.pubs {
		if pub.runner != nil {
			runners = append(runners, pub.runner)
			pub.runner = nil
		}
		pub.state = v1alpha1.State_STATE_WORKING
		pub.urls = nil
	}
	p.mu.Unlock()
	for _, r := range runners {
		r.stop()
	}
}

// nodeIsIn opens the publications after the network has let the main node in. It is
// false when the connection is over.
func (p *Provider) nodeIsIn(ctx context.Context, gen uint64, controlURL string, detectedHost bool, st NodeStatus) bool {
	// Danger 6: verify the control server actually used by tsnet matches expected controlURL.
	actualCtrl, ctrlErr := canonicalControlURL(st.ControlURL, p.allowLoopbackForMode())
	if ctrlErr != nil || actualCtrl != controlURL {
		_ = p.backend.DisconnectMain(context.Background())
		p.mu.Lock()
		if p.connectGen == gen {
			p.existingTailscaled = detectedHost
			p.resetConnectionLocked(v1alpha1.State_STATE_FAILED, "control_server_mismatch")
		}
		p.mu.Unlock()
		return false
	}

	realm := computeRealm(p.mode, actualCtrl, st.ServerPubKey, st.NodeID)
	if p.mode == ModeHeadscale && !st.NeedsAdmin && realm == "" {
		_ = p.backend.DisconnectMain(context.Background())
		p.mu.Lock()
		if p.connectGen == gen {
			p.existingTailscaled = detectedHost
			p.resetConnectionLocked(v1alpha1.State_STATE_FAILED, "missing_realm")
		}
		p.mu.Unlock()
		return false
	}

	actionVal := st.ActionURL
	p.mu.Lock()
	if p.connectGen != gen {
		p.mu.Unlock()
		return false
	}
	p.existingTailscaled = detectedHost
	p.controlURL = actualCtrl
	p.serverPubKey = strings.TrimSpace(st.ServerPubKey)
	p.realm = realm
	p.errorCode = ""
	p.actionURL = func() string { return actionVal }
	p.peerRefs = make(map[string]map[string]peerRecord)
	if st.NeedsAdmin {
		p.state = v1alpha1.State_STATE_NEEDS_ADMIN
	} else {
		p.state = v1alpha1.State_STATE_READY
	}
	p.notifyLocked()
	type pendingPub struct {
		id  string
		gen uint64
	}
	var pendingPubs []pendingPub
	if !st.NeedsAdmin {
		for _, pub := range p.pubs {
			if pub.state != v1alpha1.State_STATE_READY {
				pendingPubs = append(pendingPubs, pendingPub{id: pub.id, gen: pub.gen})
			}
		}
	}
	p.mu.Unlock()

	// Start publications that were requested before Connect finished.
	for _, pub := range pendingPubs {
		if ctx.Err() != nil {
			return false
		}
		_ = p.activatePublication(ctx, pub.id, pub.gen)
	}
	return true
}

func (p *Provider) handleConnectProgress(gen uint64, expectedCtrl string, detectedHost bool, st NodeStatus) {
	if st.ControlURL != "" {
		actualCtrl, err := canonicalControlURL(st.ControlURL, p.allowLoopbackForMode())
		if err != nil || actualCtrl != expectedCtrl {
			p.mu.Lock()
			if p.connectGen == gen {
				p.existingTailscaled = detectedHost
				p.resetConnectionLocked(v1alpha1.State_STATE_FAILED, "control_server_mismatch")
			}
			p.mu.Unlock()
			return
		}
	}
	actionVal := st.ActionURL
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.connectGen != gen {
		return
	}
	p.existingTailscaled = detectedHost
	if st.NeedsAdmin {
		p.state = v1alpha1.State_STATE_NEEDS_ADMIN
		p.errorCode = ""
		p.actionURL = func() string { return actionVal }
		p.notifyLocked()
	}
}

// Disconnect cancels any in-flight connect, stops all published app nodes and
// proxies, closes the main node, clears all peer refs, and sets STATE_OFF.
func (p *Provider) Disconnect(ctx context.Context, _ *v1alpha1.DisconnectRequest) (*v1alpha1.DisconnectResponse, error) {
	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()

	p.mu.Lock()
	cancel := p.connectCancel
	done := p.connectDone
	p.connectCancel = nil
	p.connectDone = nil
	p.connectGen++
	pubIDs := make([]string, 0, len(p.pubs))
	runners := make([]*pubRunner, 0, len(p.pubs))
	for id, pub := range p.pubs {
		pubIDs = append(pubIDs, id)
		if pub.runner != nil {
			runners = append(runners, pub.runner)
			pub.runner = nil
		}
	}
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	for _, r := range runners {
		r.stop()
	}
	failedPubs := make(map[string]bool)
	for _, id := range pubIDs {
		if err := p.backend.UnpublishApp(ctx, id); err != nil {
			failedPubs[id] = true
		}
	}
	mainErr := p.backend.DisconnectMain(ctx)
	if len(failedPubs) > 0 || mainErr != nil {
		p.mu.Lock()
		for id, pub := range p.pubs {
			if mainErr != nil || failedPubs[id] {
				pub.state = v1alpha1.State_STATE_FAILED
				pub.errorCode = "disconnect_failed"
			} else {
				pub.state = v1alpha1.State_STATE_OFF
				pub.errorCode = ""
			}
			pub.urls = nil
			pub.actionURL = nil
			pub.controlURL = ""
			pub.serverPubKey = ""
		}
		p.resetConnectionLocked(v1alpha1.State_STATE_FAILED, "disconnect_failed")
		p.mu.Unlock()
		return nil, status.Error(codes.Unavailable, "disconnect failed")
	}

	p.mu.Lock()
	for _, pub := range p.pubs {
		pub.state = v1alpha1.State_STATE_OFF
		pub.urls = nil
		pub.actionURL = nil
		pub.errorCode = ""
		pub.controlURL = ""
		pub.serverPubKey = ""
	}
	p.resetConnectionLocked(v1alpha1.State_STATE_OFF, "")
	p.mu.Unlock()
	return &v1alpha1.DisconnectResponse{}, nil
}

func validateHeadscaleControlURL(raw string, allowLoopbackHTTP bool) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("headscale requires control_url")
	}
	canon, err := canonicalControlURL(raw, allowLoopbackHTTP)
	if err != nil {
		return "", err
	}
	u, _ := url.Parse(canon)
	if u.Hostname() == officialTailscaleHost {
		return "", errors.New("headscale provider refuses official Tailscale control server")
	}
	return canon, nil
}

// canonicalControlURL validates and canonicalizes a control server URL:
//   - Requires https:// (or http:// only when allowLoopbackHTTP and host is loopback).
//   - Rejects userinfo, opaque URLs, queries, fragments, empty hostnames, and invalid ports.
//   - Lowercases scheme and host, strips trailing DNS dot, and omits default :443/:80.
func canonicalControlURL(raw string, allowLoopbackHTTP bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("empty control_url")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("invalid control_url")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return "", errors.New("control_url missing hostname")
	}
	switch scheme {
	case "https":
	case "http":
		if !allowLoopbackHTTP || !isLoopbackHost(host) {
			return "", errors.New("control_url must use https")
		}
	default:
		return "", errors.New("control_url must use https")
	}
	portStr := u.Port()
	if portStr != "" {
		port, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil || port == 0 {
			return "", errors.New("control_url port out of range")
		}
		if (scheme == "https" && port == 443) || (scheme == "http" && port == 80) {
			portStr = ""
		}
	}
	path := strings.TrimRight(u.Path, "/")
	if path != "" && path != "/" {
		return "", errors.New("control_url must not contain a path")
	}
	hostPort := host
	if strings.Contains(host, ":") {
		hostPort = "[" + host + "]"
	}
	if portStr != "" {
		hostPort = net.JoinHostPort(host, portStr)
	}
	return scheme + "://" + hostPort, nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

func decodeSettingsJSON(raw string, dst any, disallowUnknown bool) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if trimmed == "null" {
		return errors.New("settings must be a JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	if disallowUnknown {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid settings JSON: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("trailing data in settings JSON")
	}
	return nil
}
