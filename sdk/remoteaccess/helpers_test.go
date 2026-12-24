// SPDX-License-Identifier: Apache-2.0

package remoteaccess

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

func TestValidationAndHeaderHelpers(t *testing.T) {
	t.Parallel()

	// Non-canonical and lowercase X-Acasa-* keys MUST all be deleted.
	h := http.Header{
		"X-Acasa-Gateway-Token": {"forged"},
		"x-acasa-peer-ref":      {"spoof-lower"},
		"X-ACASA-PROVIDER":      {"spoof-upper"},
		"X-Normal":              {"keep"},
	}
	StripAcasaHeaders(h)
	if len(h) != 1 || h.Get("X-Normal") != "keep" {
		t.Fatalf("unexpected headers after strip: %+v", h)
	}
	if HasExternalForwardingHeaders(h) {
		t.Error("expected no forwarding headers")
	}

	// Empty-first-value, non-canonical X-Real-IP, Forwarded, Via, X-Forwarded-Proto must all be detected.
	for name, hdr := range map[string]http.Header{
		"empty-first-xff":  {"X-Forwarded-For": {"", "198.51.100.1"}},
		"non-canonical-ip": {"X-Real-IP": {"198.51.100.1"}},
		"forwarded":        {"Forwarded": {"for=198.51.100.1"}},
		"via":              {"Via": {"1.1 proxy"}},
		"xfp":              {"X-Forwarded-Proto": {"https"}},
	} {
		if !HasExternalForwardingHeaders(hdr) {
			t.Errorf("HasExternalForwardingHeaders(%s) = false, want true", name)
		}
	}

	caps := &v1alpha1.GetCapabilitiesResponse{
		Provider:         "tailscale",
		SharesSingleApps: true,
		ProvidesHttps:    true,
		Audiences:        []v1alpha1.Audience{v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK},
		Protocols:        []v1alpha1.Protocol{v1alpha1.Protocol_PROTOCOL_HTTP},
		BestIdentity:     v1alpha1.IdentityKind_IDENTITY_KIND_USER,
		SettingsSchema:   `{"type":"object"}`,
	}
	if err := ValidateCapabilities(caps); err != nil {
		t.Fatalf("ValidateCapabilities: %v", err)
	}

	// Invalid capabilities cases.
	for name, badCaps := range map[string]*v1alpha1.GetCapabilitiesResponse{
		"nil":              nil,
		"trailing-hyphen":  {Provider: "tailscale-", Audiences: caps.Audiences, Protocols: caps.Protocols, BestIdentity: caps.BestIdentity},
		"dup-audience":     {Provider: "ts", Audiences: []v1alpha1.Audience{v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK, v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK}, Protocols: caps.Protocols, BestIdentity: caps.BestIdentity},
		"unknown-audience": {Provider: "ts", Audiences: []v1alpha1.Audience{v1alpha1.Audience(99)}, Protocols: caps.Protocols, BestIdentity: caps.BestIdentity},
		"unknown-proto":    {Provider: "ts", Audiences: caps.Audiences, Protocols: []v1alpha1.Protocol{v1alpha1.Protocol(99)}, BestIdentity: caps.BestIdentity},
		"unspec-identity":  {Provider: "ts", Audiences: caps.Audiences, Protocols: caps.Protocols, BestIdentity: v1alpha1.IdentityKind_IDENTITY_KIND_UNSPECIFIED},
		"bad-schema":       {Provider: "ts", Audiences: caps.Audiences, Protocols: caps.Protocols, BestIdentity: caps.BestIdentity, SettingsSchema: "[1,2]"},
	} {
		if err := ValidateCapabilities(badCaps); err == nil {
			t.Errorf("ValidateCapabilities(%s) should fail", name)
		}
	}

	// ValidatePublishRequest negative cases.
	for name, tc := range map[string]struct {
		req  *v1alpha1.PublishRequest
		caps *v1alpha1.GetCapabilitiesResponse
	}{
		"nil-req":          {nil, caps},
		"nil-caps":         {&v1alpha1.PublishRequest{Id: "p1", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Target: "/run/acasa/gw.sock", Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK}, nil},
		"unspec-audience":  {&v1alpha1.PublishRequest{Id: "p1", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Target: "/run/acasa/gw.sock", Audience: v1alpha1.Audience_AUDIENCE_UNSPECIFIED}, caps},
		"widen-internet":   {&v1alpha1.PublishRequest{Id: "p1", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Target: "/run/acasa/gw.sock", Audience: v1alpha1.Audience_AUDIENCE_INTERNET}, caps},
		"unsupported-tcp":  {&v1alpha1.PublishRequest{Id: "p1", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_TCP, Target: "/run/acasa/gw.sock", Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK}, caps},
		"port-overflow":    {&v1alpha1.PublishRequest{Id: "p1", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Port: 70000, Target: "/run/acasa/gw.sock", Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK}, caps},
		"trailing-hyphen":  {&v1alpha1.PublishRequest{Id: "p1", Name: "photos-", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Target: "/run/acasa/gw.sock", Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK}, caps},
		"root-target":      {&v1alpha1.PublishRequest{Id: "p1", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Target: "/", Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK}, caps},
		"traversal-target": {&v1alpha1.PublishRequest{Id: "p1", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Target: "/run/acasa/../gw.sock", Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK}, caps},
		"ctrl-char-target": {&v1alpha1.PublishRequest{Id: "p1", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Target: "/run/acasa/gw\t.sock", Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK}, caps},
		"long-sun-path":    {&v1alpha1.PublishRequest{Id: "p1", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Target: "/" + strings.Repeat("a", 110), Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK}, caps},
	} {
		if err := ValidatePublishRequest(tc.req, tc.caps); err == nil {
			t.Errorf("ValidatePublishRequest(%s) should fail", name)
		}
	}

	if err := ValidatePublishRequest(&v1alpha1.PublishRequest{
		Id: "pub-1", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Target: "/run/acasa/gateway.sock", Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}, caps); err != nil {
		t.Fatalf("valid PublishRequest failed: %v", err)
	}

	if !CanAutoSignIn(&v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "u-123", Realm: "tailscale.com", MustMatch: "maria"}) {
		t.Error("permanent user ID with realm and valid must_match should allow auto sign-in")
	}
	badPeers := []*v1alpha1.IdentifyPeerResponse{
		nil,
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "u-123"},                                                        // empty realm
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "u-123", Realm: "0"},                                            // zero realm
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "0", Realm: "tailscale.com"},                                    // zero subject
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "00", Realm: "tailscale.com"},                                   // multi-zero subject
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "0x0", Realm: "tailscale.com"},                                  // hex zero subject
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "00000000-0000-0000-0000-000000000000", Realm: "tailscale.com"}, // nil UUID
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "maria@example.com", Realm: "netbird"},                          // email @
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "maria\uff20example.com", Realm: "netbird"},                     // fullwidth @
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "Maria", DisplayName: "Maria", Realm: "netbird"},                // matches display name
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "Jose\u0301", DisplayName: "Jos\u00e9", Realm: "netbird"},       // NFD vs NFC match
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "maria-id", Email: "maria-id", Realm: "netbird"},                // matches email
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "\u200b", Realm: "tailscale.com"},                               // ZWSP invisible Cf
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "u-123", Realm: "tailscale.com", MustMatch: "maria\r\n"},        // control in must_match
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: " u-123 ", Realm: "tailscale.com"},                              // padded whitespace
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "u-123\n", Realm: "tailscale.com"},                              // newline control
		{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: string([]byte{0xff}), Realm: "tailscale.com"},                   // invalid UTF-8
	}
	for i, bp := range badPeers {
		if CanAutoSignIn(bp) {
			t.Errorf("badPeers[%d] (%+v) allowed auto sign-in, want false", i, bp)
		}
	}
	for _, kind := range []v1alpha1.IdentityKind{
		v1alpha1.IdentityKind_IDENTITY_KIND_UNSPECIFIED,
		v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE,
		v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY,
	} {
		if CanAutoSignIn(&v1alpha1.IdentifyPeerResponse{Kind: kind, Subject: "x", Realm: "tailscale.com"}) {
			t.Errorf("kind %s must NOT allow auto sign-in", kind)
		}
	}

	// ValidateMakeDeviceRequest and ValidateSetDevicesRequest (#49) enforce manages_devices.
	wgCaps := &v1alpha1.GetCapabilitiesResponse{Provider: "wireguard", ManagesDevices: true}
	tsCaps := &v1alpha1.GetCapabilitiesResponse{Provider: "tailscale", ManagesDevices: false}

	if err := ValidateMakeDeviceRequest(&v1alpha1.MakeDeviceRequest{Number: 2}, tsCaps); err == nil {
		t.Error("expected MakeDevice on manages_devices=false provider to fail")
	}
	if err := ValidateMakeDeviceRequest(&v1alpha1.MakeDeviceRequest{Number: 0}, wgCaps); err == nil {
		t.Error("expected zero device number to fail")
	}
	if err := ValidateMakeDeviceRequest(&v1alpha1.MakeDeviceRequest{Number: 2}, wgCaps); err != nil {
		t.Errorf("valid MakeDeviceRequest failed: %v", err)
	}
	if err := ValidateSetDevicesRequest(&v1alpha1.SetDevicesRequest{
		Devices: []*v1alpha1.Device{
			{Subject: "wg-pub-1", Number: 2, PublicationIds: []string{"pub-1"}},
			{Subject: "wg-pub-2", Number: 3, PublicationIds: []string{"pub-1"}},
		},
	}, wgCaps); err != nil {
		t.Errorf("valid SetDevicesRequest failed: %v", err)
	}
	if err := ValidateSetDevicesRequest(&v1alpha1.SetDevicesRequest{}, tsCaps); err == nil {
		t.Error("expected SetDevices on manages_devices=false provider to fail")
	}
	if err := ValidateSetDevicesRequest(&v1alpha1.SetDevicesRequest{
		Devices: []*v1alpha1.Device{
			{Subject: "wg-pub-1", Number: 2},
			{Subject: "wg-pub-1", Number: 3},
		},
	}, wgCaps); err == nil {
		t.Error("expected duplicate device subject to fail")
	}
	if err := ValidateSetDevicesRequest(&v1alpha1.SetDevicesRequest{
		Devices: []*v1alpha1.Device{
			{Subject: "wg-pub-1", Number: 2},
			{Subject: "wg-pub-2", Number: 2},
		},
	}, wgCaps); err == nil {
		t.Error("expected duplicate device number to fail")
	}
}

func TestSecretFieldsHaveDebugRedactOption(t *testing.T) {
	t.Parallel()

	checks := []struct {
		msg   protoreflect.MessageDescriptor
		field protoreflect.Name
	}{
		{(&v1alpha1.SetGatewayTokenRequest{}).ProtoReflect().Descriptor(), "token"},
		{(&v1alpha1.ConnectRequest{}).ProtoReflect().Descriptor(), "settings"},
		{(&v1alpha1.WatchStatusResponse{}).ProtoReflect().Descriptor(), "action_url"},
		{(&v1alpha1.Publication{}).ProtoReflect().Descriptor(), "action_url"},
		{(&v1alpha1.IdentifyPeerRequest{}).ProtoReflect().Descriptor(), "peer_ref"},
		{(&v1alpha1.MakeDeviceResponse{}).ProtoReflect().Descriptor(), "settings"},
	}
	for _, c := range checks {
		fd := c.msg.Fields().ByName(c.field)
		if fd == nil {
			t.Fatalf("field %s.%s not found", c.msg.Name(), c.field)
		}
		opts, _ := fd.Options().(*descriptorpb.FieldOptions)
		if opts == nil || !opts.GetDebugRedact() {
			t.Errorf("field %s.%s missing [debug_redact = true]", c.msg.Name(), c.field)
		}
	}
}

func TestRemoteAccessGRPCUnixSocketRoundTrip(t *testing.T) {
	t.Parallel()

	sock := filepath.Join(t.TempDir(), "provider.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	srv := grpc.NewServer()
	v1alpha1.RegisterRemoteAccessProviderServiceServer(srv, &fakeProvider{})
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("unix://"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	client := v1alpha1.NewRemoteAccessProviderServiceClient(conn)
	caps, err := client.GetCapabilities(t.Context(), &v1alpha1.GetCapabilitiesRequest{})
	if err != nil || caps.GetProvider() != "fake-provider" {
		t.Fatalf("GetCapabilities = %+v, %v", caps, err)
	}
	if _, err := client.SetGatewayToken(t.Context(), &v1alpha1.SetGatewayTokenRequest{Token: "in-memory-only"}); err != nil {
		t.Fatalf("SetGatewayToken: %v", err)
	}
	if _, err := client.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "pub-1", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Target: "/run/acasa/gateway.sock", Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	peer, err := client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-1", PeerRef: "ref-1"})
	if err != nil || !CanAutoSignIn(peer) || peer.GetSubject() != "ts-user-42" {
		t.Fatalf("IdentifyPeer = %+v, %v", peer, err)
	}
	stream, err := client.WatchStatus(t.Context(), &v1alpha1.WatchStatusRequest{})
	if err != nil {
		t.Fatalf("WatchStatus: %v", err)
	}
	st, err := stream.Recv()
	if err != nil || st.GetState() != v1alpha1.State_STATE_READY {
		t.Fatalf("WatchStatus recv = %+v, %v", st, err)
	}
}

type fakeProvider struct {
	v1alpha1.UnimplementedRemoteAccessProviderServiceServer
	caps *v1alpha1.GetCapabilitiesResponse
}

func (f *fakeProvider) getCaps() *v1alpha1.GetCapabilitiesResponse {
	if f.caps == nil {
		f.caps = &v1alpha1.GetCapabilitiesResponse{
			Provider:         "fake-provider",
			SharesSingleApps: true,
			ProvidesHttps:    true,
			Audiences:        []v1alpha1.Audience{v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK},
			Protocols:        []v1alpha1.Protocol{v1alpha1.Protocol_PROTOCOL_HTTP},
			BestIdentity:     v1alpha1.IdentityKind_IDENTITY_KIND_USER,
		}
	}
	return f.caps
}

func (f *fakeProvider) GetCapabilities(context.Context, *v1alpha1.GetCapabilitiesRequest) (*v1alpha1.GetCapabilitiesResponse, error) {
	return f.getCaps(), nil
}

func (f *fakeProvider) SetGatewayToken(_ context.Context, req *v1alpha1.SetGatewayTokenRequest) (*v1alpha1.SetGatewayTokenResponse, error) {
	if req.GetToken() == "" {
		return nil, status.Error(codes.InvalidArgument, "empty token")
	}
	return &v1alpha1.SetGatewayTokenResponse{}, nil
}

func (f *fakeProvider) Publish(_ context.Context, req *v1alpha1.PublishRequest) (*v1alpha1.PublishResponse, error) {
	if err := ValidatePublishRequest(req, f.getCaps()); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &v1alpha1.PublishResponse{}, nil
}

func (f *fakeProvider) IdentifyPeer(_ context.Context, req *v1alpha1.IdentifyPeerRequest) (*v1alpha1.IdentifyPeerResponse, error) {
	if req.GetPeerRef() == "ref-1" {
		return &v1alpha1.IdentifyPeerResponse{
			Kind:        v1alpha1.IdentityKind_IDENTITY_KIND_USER,
			Subject:     "ts-user-42",
			DisplayName: "Maria",
			Realm:       "tailscale.com",
		}, nil
	}
	return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}, nil
}

func (f *fakeProvider) WatchStatus(_ *v1alpha1.WatchStatusRequest, stream grpc.ServerStreamingServer[v1alpha1.WatchStatusResponse]) error {
	return stream.Send(&v1alpha1.WatchStatusResponse{State: v1alpha1.State_STATE_READY})
}
