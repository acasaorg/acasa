// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess

import (
	"context"
	"encoding/json"
	"strings"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

type publishedTarget struct {
	audience v1alpha1.Audience
	protocol v1alpha1.Protocol
}

type server struct {
	v1alpha1.UnimplementedRemoteAccessProviderServer

	provider Provider
	stopping <-chan struct{} // closed when the program stops, or nil

	mu           sync.Mutex
	publications map[string]publishedTarget
	changing     map[string]*appLock // of apps with a Publish or Unpublish now
}

// appLock lets one Publish or Unpublish of an app run at a time.
type appLock struct {
	held  chan struct{} // full while somebody has the lock
	users int           // who has it or waits for it, guarded by server.mu
}

// lockApp waits for other changes of the same app, but not for longer than the
// caller does. A call that was given up must not change anything later.
func (s *server) lockApp(ctx context.Context, id string) (unlock func(), err error) {
	s.mu.Lock()
	l := s.changing[id]
	if l == nil {
		l = &appLock{held: make(chan struct{}, 1)}
		s.changing[id] = l
	}
	l.users++
	s.mu.Unlock()
	leave := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if l.users--; l.users == 0 {
			delete(s.changing, id)
		}
	}
	select {
	case l.held <- struct{}{}:
	case <-ctx.Done():
		leave()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	unlock = func() { <-l.held; leave() }
	if err := ctx.Err(); err != nil { // both were ready
		unlock()
		return nil, status.FromContextError(err).Err()
	}
	return unlock, nil
}

func newServer(provider Provider) *server {
	return &server{provider: provider, publications: map[string]publishedTarget{}, changing: map[string]*appLock{}}
}

func (s *server) capabilities(ctx context.Context) (*v1alpha1.GetCapabilitiesResponse, error) {
	caps, err := s.provider.GetCapabilities(ctx, &v1alpha1.GetCapabilitiesRequest{})
	if err != nil {
		return nil, err
	}
	if caps == nil {
		return nil, status.Error(codes.Internal, "provider returned no capabilities")
	}
	if caps.GetProvider() == "" {
		return nil, status.Error(codes.Internal, "provider returned an empty name")
	}
	if schema := caps.GetSettingsSchema(); schema != "" && !json.Valid([]byte(schema)) {
		return nil, status.Error(codes.Internal, "provider returned an invalid settings schema")
	}
	return caps, nil
}

func (s *server) GetCapabilities(ctx context.Context, _ *v1alpha1.GetCapabilitiesRequest) (*v1alpha1.GetCapabilitiesResponse, error) {
	return s.capabilities(ctx)
}

func (s *server) SetGatewayToken(ctx context.Context, req *v1alpha1.SetGatewayTokenRequest) (*v1alpha1.SetGatewayTokenResponse, error) {
	if req.GetToken() == "" {
		return nil, status.Error(codes.InvalidArgument, "gateway token must not be empty")
	}
	return s.provider.SetGatewayToken(ctx, req)
}

func (s *server) Connect(ctx context.Context, req *v1alpha1.ConnectRequest) (*v1alpha1.ConnectResponse, error) {
	if !json.Valid([]byte(req.GetSettings())) {
		return nil, status.Error(codes.InvalidArgument, "settings must be valid JSON")
	}
	return s.provider.Connect(ctx, req)
}

func (s *server) Disconnect(ctx context.Context, req *v1alpha1.DisconnectRequest) (*v1alpha1.DisconnectResponse, error) {
	return s.provider.Disconnect(ctx, req)
}

func (s *server) WatchStatus(req *v1alpha1.WatchStatusRequest, stream grpc.ServerStreamingServer[v1alpha1.WatchStatusResponse]) error {
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	go func() {
		select {
		case <-s.stopping:
			cancel()
		case <-ctx.Done():
		}
	}()
	err := s.provider.WatchStatus(ctx, req, func(res *v1alpha1.WatchStatusResponse) error {
		if res == nil || res.GetState() == v1alpha1.State_STATE_UNSPECIFIED {
			return status.Error(codes.Internal, "provider sent a status without a state")
		}
		return stream.Send(res)
	})
	if ctx.Err() != nil && stream.Context().Err() == nil {
		return status.Error(codes.Unavailable, "the provider stops")
	}
	return err
}

func (s *server) Publish(ctx context.Context, req *v1alpha1.PublishRequest) (*v1alpha1.PublishResponse, error) {
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "publication id must not be empty")
	}
	if req.GetProtocol() == v1alpha1.Protocol_PROTOCOL_UNSPECIFIED {
		return nil, status.Error(codes.InvalidArgument, "protocol must not be unspecified")
	}
	if req.GetAudience() == v1alpha1.Audience_AUDIENCE_UNSPECIFIED {
		return nil, status.Error(codes.InvalidArgument, "audience must not be unspecified")
	}
	caps, err := s.capabilities(ctx)
	if err != nil {
		return nil, err
	}
	if !hasProtocol(caps.GetProtocols(), req.GetProtocol()) {
		return nil, status.Error(codes.InvalidArgument, "provider does not support this protocol")
	}
	if !hasAudience(caps.GetAudiences(), req.GetAudience()) {
		return nil, status.Error(codes.InvalidArgument, "provider does not support this audience")
	}
	next := publishedTarget{audience: req.GetAudience(), protocol: req.GetProtocol()}
	unlock, err := s.lockApp(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	defer unlock()
	// The provider may change it before it returns, or fail halfway. Until it
	// succeeds, whoever comes could be from the old or the new audience.
	s.mu.Lock()
	if before, known := s.publications[req.GetId()]; known {
		s.publications[req.GetId()] = stricter(before, next)
	}
	s.mu.Unlock()
	res, err := s.provider.Publish(ctx, req)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.publications[req.GetId()] = next
	s.mu.Unlock()
	if res == nil {
		res = &v1alpha1.PublishResponse{}
	}
	return res, nil
}

func (s *server) Unpublish(ctx context.Context, req *v1alpha1.UnpublishRequest) (*v1alpha1.UnpublishResponse, error) {
	unlock, err := s.lockApp(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	defer unlock()
	// If this fails, nobody knows who can still reach the app. Nobody signs in to
	// it until it is published again.
	s.mu.Lock()
	if pub, known := s.publications[req.GetId()]; known {
		pub.protocol = v1alpha1.Protocol_PROTOCOL_TCP
		s.publications[req.GetId()] = pub
	}
	s.mu.Unlock()
	res, err := s.provider.Unpublish(ctx, req)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	delete(s.publications, req.GetId())
	s.mu.Unlock()
	if res == nil {
		res = &v1alpha1.UnpublishResponse{}
	}
	return res, nil
}

func (s *server) IdentifyPeer(ctx context.Context, req *v1alpha1.IdentifyPeerRequest) (*v1alpha1.IdentifyPeerResponse, error) {
	pub, known := s.published(req.GetPublicationId())
	if !known || pub.protocol == v1alpha1.Protocol_PROTOCOL_TCP {
		return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}, nil
	}
	res, err := s.provider.IdentifyPeer(ctx, req)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, status.Error(codes.Internal, "provider returned no identity")
	}
	// It may have changed while the provider answered.
	now, known := s.published(req.GetPublicationId())
	if pub = stricter(pub, now); !known || pub.protocol == v1alpha1.Protocol_PROTOCOL_TCP {
		return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}, nil
	}
	return sanitizeIdentity(res, pub.audience == v1alpha1.Audience_AUDIENCE_INTERNET), nil
}

func (s *server) published(id string) (publishedTarget, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pub, known := s.publications[id]
	return pub, known
}

// stricter returns what gives the least identity.
func stricter(a, b publishedTarget) publishedTarget {
	if b.audience == v1alpha1.Audience_AUDIENCE_INTERNET {
		a.audience = b.audience
	}
	if b.protocol == v1alpha1.Protocol_PROTOCOL_TCP {
		a.protocol = b.protocol
	}
	return a
}

func (s *server) MakeDevice(ctx context.Context, req *v1alpha1.MakeDeviceRequest) (*v1alpha1.MakeDeviceResponse, error) {
	if err := s.requireDeviceManagement(ctx); err != nil {
		return nil, err
	}
	if req.GetNumber() == 0 {
		return nil, status.Error(codes.InvalidArgument, "device number must not be zero")
	}
	return s.provider.MakeDevice(ctx, req)
}

func (s *server) SetDevices(ctx context.Context, req *v1alpha1.SetDevicesRequest) (*v1alpha1.SetDevicesResponse, error) {
	if err := s.requireDeviceManagement(ctx); err != nil {
		return nil, err
	}
	if err := validateDevices(req.GetDevices()); err != nil {
		return nil, err
	}
	res, err := s.provider.SetDevices(ctx, req)
	if err != nil {
		return nil, err
	}
	if res == nil {
		res = &v1alpha1.SetDevicesResponse{}
	}
	return res, nil
}

func (s *server) requireDeviceManagement(ctx context.Context) error {
	caps, err := s.capabilities(ctx)
	if err != nil {
		return err
	}
	if !caps.GetManagesDevices() {
		return status.Error(codes.Unimplemented, "provider does not manage devices")
	}
	return nil
}

func hasAudience(values []v1alpha1.Audience, wanted v1alpha1.Audience) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func hasProtocol(values []v1alpha1.Protocol, wanted v1alpha1.Protocol) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func validateDevices(devices []*v1alpha1.Device) error {
	subjects := make(map[string]bool, len(devices))
	numbers := make(map[uint32]bool, len(devices))
	for _, device := range devices {
		if device == nil {
			return status.Error(codes.InvalidArgument, "device is missing")
		}
		if device.GetSubject() == "" {
			return status.Error(codes.InvalidArgument, "device subject must not be empty")
		}
		if device.GetNumber() == 0 {
			return status.Error(codes.InvalidArgument, "device number must not be zero")
		}
		if subjects[device.GetSubject()] {
			return status.Error(codes.InvalidArgument, "device subject is listed twice")
		}
		if numbers[device.GetNumber()] {
			return status.Error(codes.InvalidArgument, "device number is listed twice")
		}
		subjects[device.GetSubject()] = true
		numbers[device.GetNumber()] = true
	}
	return nil
}

// isAddressOrName finds IDs that aren't permanent: somebody else can get the
// same email address or name later.
func isAddressOrName(subject string, res *v1alpha1.IdentifyPeerResponse) bool {
	return strings.Contains(subject, "@") ||
		strings.EqualFold(subject, strings.TrimSpace(res.GetEmail())) ||
		strings.EqualFold(subject, strings.TrimSpace(res.GetDisplayName()))
}

// sanitizeIdentity enforces the contract rules on every identity: empty or
// zero IDs are no identity, addresses and names never sign in, and an internet publication
// never returns an identity that signs in.
func sanitizeIdentity(res *v1alpha1.IdentifyPeerResponse, internet bool) *v1alpha1.IdentifyPeerResponse {
	out := &v1alpha1.IdentifyPeerResponse{
		Kind:        res.GetKind(),
		Subject:     res.GetSubject(),
		DisplayName: res.GetDisplayName(),
		Email:       res.GetEmail(),
		Realm:       res.GetRealm(),
		MustMatch:   res.GetMustMatch(),
	}
	switch out.Kind {
	case v1alpha1.IdentityKind_IDENTITY_KIND_USER, v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE:
		trimmedSubject := strings.TrimSpace(out.Subject)
		if trimmedSubject == "" || trimmedSubject == "0" || strings.TrimSpace(out.Realm) == "" {
			return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}
		}
		if internet || isAddressOrName(trimmedSubject, out) {
			if out.DisplayName != "" || out.Email != "" {
				return &v1alpha1.IdentifyPeerResponse{
					Kind:        v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY,
					DisplayName: out.DisplayName,
					Email:       out.Email,
				}
			}
			return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}
		}
	case v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY:
		out.Subject, out.Realm, out.MustMatch = "", "", ""
	default:
		return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}
	}
	return out
}
