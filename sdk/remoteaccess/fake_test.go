// SPDX-License-Identifier: Apache-2.0

package remoteaccess_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const fakeSchema = `{"type":"object","properties":{"endpoint":{"type":"string"}},"additionalProperties":false}`

type fakeOptions struct {
	audiences      []v1alpha1.Audience
	protocols      []v1alpha1.Protocol
	managesDevices bool
}

type fakeProvider struct {
	mu sync.Mutex

	caps  *v1alpha1.GetCapabilitiesResponse
	token remoteaccess.GatewayToken

	state        v1alpha1.State
	realm        string
	publications map[string]*v1alpha1.Publication
	requests     map[string]*v1alpha1.PublishRequest
	order        []string
	peers        map[string]*v1alpha1.IdentifyPeerResponse
	devices      []*v1alpha1.Device
	nextKey      int
	watch        chan struct{}
}

func newFakeProvider(opts fakeOptions) *fakeProvider {
	if len(opts.audiences) == 0 {
		opts.audiences = []v1alpha1.Audience{
			v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
			v1alpha1.Audience_AUDIENCE_INTERNET,
		}
	}
	if len(opts.protocols) == 0 {
		opts.protocols = []v1alpha1.Protocol{
			v1alpha1.Protocol_PROTOCOL_HTTP,
			v1alpha1.Protocol_PROTOCOL_TCP,
		}
	}
	return &fakeProvider{
		caps: &v1alpha1.GetCapabilitiesResponse{
			Provider:         "fake",
			SharesSingleApps: true,
			ProvidesHttps:    true,
			Audiences:        opts.audiences,
			Protocols:        opts.protocols,
			BestIdentity:     v1alpha1.IdentityKind_IDENTITY_KIND_USER,
			SettingsSchema:   fakeSchema,
			ManagesDevices:   opts.managesDevices,
		},
		state:        v1alpha1.State_STATE_OFF,
		publications: map[string]*v1alpha1.Publication{},
		requests:     map[string]*v1alpha1.PublishRequest{},
		peers:        map[string]*v1alpha1.IdentifyPeerResponse{},
		watch:        make(chan struct{}),
	}
}

func (p *fakeProvider) GetCapabilities(context.Context, *v1alpha1.GetCapabilitiesRequest) (*v1alpha1.GetCapabilitiesResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return proto.Clone(p.caps).(*v1alpha1.GetCapabilitiesResponse), nil
}

func (p *fakeProvider) SetGatewayToken(_ context.Context, req *v1alpha1.SetGatewayTokenRequest) (*v1alpha1.SetGatewayTokenResponse, error) {
	if err := p.token.Set(req.GetToken()); err != nil {
		return nil, err
	}
	return &v1alpha1.SetGatewayTokenResponse{}, nil
}

func (p *fakeProvider) Connect(context.Context, *v1alpha1.ConnectRequest) (*v1alpha1.ConnectResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state = v1alpha1.State_STATE_READY
	p.realm = "fake:realm"
	p.changedLocked()
	return &v1alpha1.ConnectResponse{}, nil
}

func (p *fakeProvider) Disconnect(context.Context, *v1alpha1.DisconnectRequest) (*v1alpha1.DisconnectResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state = v1alpha1.State_STATE_OFF
	p.realm = ""
	p.changedLocked()
	return &v1alpha1.DisconnectResponse{}, nil
}

func (p *fakeProvider) WatchStatus(ctx context.Context, _ *v1alpha1.WatchStatusRequest, send func(*v1alpha1.WatchStatusResponse) error) error {
	for {
		snapshot, changed := p.snapshot()
		if err := send(snapshot); err != nil {
			return err
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (p *fakeProvider) snapshot() (*v1alpha1.WatchStatusResponse, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	res := &v1alpha1.WatchStatusResponse{State: p.state, Realm: p.realm}
	for _, id := range p.order {
		publication, ok := p.publications[id]
		if !ok {
			continue
		}
		res.Publications = append(res.Publications, proto.Clone(publication).(*v1alpha1.Publication))
	}
	return res, p.watch
}

func (p *fakeProvider) changedLocked() {
	close(p.watch)
	p.watch = make(chan struct{})
}

func (p *fakeProvider) Publish(_ context.Context, req *v1alpha1.PublishRequest) (*v1alpha1.PublishResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, exists := p.publications[req.GetId()]
	if !exists {
		p.order = append(p.order, req.GetId())
	}
	if before := p.requests[req.GetId()]; before != nil && before.GetAudience() != req.GetAudience() {
		for key := range p.peers {
			if strings.HasPrefix(key, req.GetId()+"\x00") {
				delete(p.peers, key)
			}
		}
	}
	p.requests[req.GetId()] = proto.Clone(req).(*v1alpha1.PublishRequest)
	urls := []string{fmt.Sprintf("https://%s.fake/%d", req.GetName(), req.GetPort())}
	p.publications[req.GetId()] = &v1alpha1.Publication{
		Id:    req.GetId(),
		State: v1alpha1.State_STATE_READY,
		Urls:  urls,
	}
	p.changedLocked()
	return &v1alpha1.PublishResponse{}, nil
}

func (p *fakeProvider) Unpublish(_ context.Context, req *v1alpha1.UnpublishRequest) (*v1alpha1.UnpublishResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, exists := p.publications[req.GetId()]; !exists {
		return &v1alpha1.UnpublishResponse{}, nil
	}
	delete(p.publications, req.GetId())
	delete(p.requests, req.GetId())
	kept := p.order[:0]
	for _, id := range p.order {
		if id != req.GetId() {
			kept = append(kept, id)
		}
	}
	p.order = kept
	p.changedLocked()
	return &v1alpha1.UnpublishResponse{}, nil
}

func (p *fakeProvider) IdentifyPeer(_ context.Context, req *v1alpha1.IdentifyPeerRequest) (*v1alpha1.IdentifyPeerResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ref := req.GetPeerRef()
	if ref == "forged" || ref == "relay" {
		return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}, nil
	}
	key := req.GetPublicationId() + "\x00" + ref
	if res, ok := p.peers[key]; ok {
		return proto.Clone(res).(*v1alpha1.IdentifyPeerResponse), nil
	}
	return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}, nil
}

func (p *fakeProvider) MakeDevice(_ context.Context, req *v1alpha1.MakeDeviceRequest) (*v1alpha1.MakeDeviceResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nextKey++
	subject := fmt.Sprintf("key-%d", p.nextKey)
	return &v1alpha1.MakeDeviceResponse{
		Subject:  subject,
		Settings: fmt.Sprintf("wireguard://%s?number=%d", subject, req.GetNumber()),
	}, nil
}

func (p *fakeProvider) SetDevices(_ context.Context, req *v1alpha1.SetDevicesRequest) (*v1alpha1.SetDevicesResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.devices = make([]*v1alpha1.Device, 0, len(req.GetDevices()))
	for _, device := range req.GetDevices() {
		p.devices = append(p.devices, proto.Clone(device).(*v1alpha1.Device))
	}
	return &v1alpha1.SetDevicesResponse{}, nil
}

func (p *fakeProvider) seedPeer(publicationID, ref string, res *v1alpha1.IdentifyPeerResponse) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.peers[publicationID+"\x00"+ref] = proto.Clone(res).(*v1alpha1.IdentifyPeerResponse)
}

// visit makes Maria open a published app.
func (p *fakeProvider) visit(t *testing.T, id string) {
	t.Helper()
	ref := rand.Text()
	p.seedPeer(id, ref, &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "1001", DisplayName: "Maria", Email: "maria@example.com", Realm: "fake:realm",
	})
	p.mu.Lock()
	target := p.requests[id].GetTarget()
	p.mu.Unlock()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://photos.fake/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.forwardHeaders(req.Header, ref); err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", target)
	}}
	res, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
}

func (p *fakeProvider) forwardHeaders(headers http.Header, peerRef string) error {
	return p.token.ForwardHeaders(headers, peerRef)
}

func (p *fakeProvider) verifyHeaders(headers http.Header) (string, bool) {
	return p.token.VerifyForwardHeaders(headers)
}
