// SPDX-License-Identifier: Apache-2.0

package remoteaccess_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"strings"
	"sync"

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

	broken bool              // the server of the network doesn't answer
	access map[string]string // from an address in the network to a person
	refs   map[string]string // from a publication and reference to an address
	conns  map[net.Conn]string
	bug    string // one mistake, see broken_test.go
}

const mariasAddress, evesAddress = "100.64.0.1", "100.64.0.2"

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
		access:       map[string]string{mariasAddress: "1001", evesAddress: "1002"},
		refs:         map[string]string{},
		conns:        map[net.Conn]string{},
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

var errBroken = errors.New("no answer from the network")

func (p *fakeProvider) Connect(context.Context, *v1alpha1.ConnectRequest) (*v1alpha1.ConnectResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.changedLocked()
	if p.broken {
		p.setLocked(v1alpha1.State_STATE_FAILED)
		return nil, errBroken
	}
	p.setLocked(v1alpha1.State_STATE_READY)
	return &v1alpha1.ConnectResponse{}, nil
}

func (p *fakeProvider) Disconnect(context.Context, *v1alpha1.DisconnectRequest) (*v1alpha1.DisconnectResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.changedLocked()
	if p.broken && p.bug != "a failed Disconnect is a success" {
		p.setLocked(v1alpha1.State_STATE_FAILED)
		return nil, errBroken
	}
	p.setLocked(v1alpha1.State_STATE_OFF)
	if p.bug != "connections survive Disconnect" {
		p.hangUpLocked("")
	}
	return &v1alpha1.DisconnectResponse{}, nil
}

// setLocked changes the state, and that of the apps with it.
func (p *fakeProvider) setLocked(state v1alpha1.State) {
	p.state, p.realm = state, ""
	if state == v1alpha1.State_STATE_READY {
		p.realm = "fake:realm"
	} else if p.bug == "apps are ready while it is off" {
		return
	}
	for id := range p.publications {
		p.showLocked(id)
	}
}

func (p *fakeProvider) showLocked(id string) {
	req := p.requests[id]
	p.publications[id] = &v1alpha1.Publication{Id: id, State: p.state}
	if p.state == v1alpha1.State_STATE_READY || p.bug == "apps are ready while it is off" {
		p.publications[id].State = v1alpha1.State_STATE_READY
		p.publications[id].Urls = []string{fmt.Sprintf("https://%s.fake/%d", req.GetName(), req.GetPort())}
	}
}

// hangUpLocked closes the connections of an app, or of all.
func (p *fakeProvider) hangUpLocked(id string) {
	for conn, of := range p.conns {
		if id == "" || of == id {
			_ = conn.Close()
			delete(p.conns, conn)
		}
	}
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
	if before := p.requests[req.GetId()]; before != nil {
		if before.GetAudience() != req.GetAudience() {
			ofApp := func(key, _ string) bool { return strings.HasPrefix(key, req.GetId()+"\x00") }
			maps.DeleteFunc(p.refs, ofApp)
			maps.DeleteFunc(p.peers, func(key string, _ *v1alpha1.IdentifyPeerResponse) bool { return ofApp(key, "") })
		}
		if before.GetProtocol() != req.GetProtocol() && p.bug != "connections survive another protocol" {
			p.hangUpLocked(req.GetId())
		}
	}
	p.requests[req.GetId()] = proto.Clone(req).(*v1alpha1.PublishRequest)
	p.showLocked(req.GetId())
	p.changedLocked()
	return &v1alpha1.PublishResponse{}, nil
}

func (p *fakeProvider) Unpublish(_ context.Context, req *v1alpha1.UnpublishRequest) (*v1alpha1.UnpublishResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, exists := p.publications[req.GetId()]; !exists {
		return &v1alpha1.UnpublishResponse{}, nil
	}
	if p.broken && p.bug != "a failed Unpublish is a success" {
		p.publications[req.GetId()].State = v1alpha1.State_STATE_FAILED
		p.publications[req.GetId()].ErrorCode = "network_unreachable"
		p.changedLocked()
		if p.bug == "forgets an app that it couldn't stop" {
			delete(p.publications, req.GetId())
		}
		return nil, errBroken
	}
	if p.bug != "connections survive Unpublish" {
		p.hangUpLocked(req.GetId())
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
	if person := p.access[p.refs[key]]; person != "" {
		return &v1alpha1.IdentifyPeerResponse{
			Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: person, DisplayName: "Maria", Email: "maria@example.com", Realm: "fake:realm",
		}, nil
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

// comeIn forwards a connection of Maria to an app. Over HTTP, that is one request.
func (p *fakeProvider) comeIn(ctx context.Context, id string) (net.Conn, error) {
	p.mu.Lock()
	req := p.requests[id]
	p.mu.Unlock()
	if req == nil {
		return nil, errors.New("no such app")
	}
	gateway, err := (&net.Dialer{}).DialContext(ctx, "unix", req.GetTarget())
	if err != nil {
		return nil, err
	}
	visitor, here := net.Pipe()
	p.mu.Lock()
	p.conns[gateway] = id
	p.mu.Unlock()
	go func() {
		defer func() { _ = here.Close(); _ = gateway.Close() }()
		from := bufio.NewReader(here)
		if req.GetProtocol() == v1alpha1.Protocol_PROTOCOL_HTTP && p.forwardRequest(id, from, gateway) != nil {
			return
		}
		go func() { _, _ = io.Copy(gateway, from); _ = gateway.Close() }()
		_, _ = io.Copy(here, gateway)
	}()
	return visitor, nil
}

func (p *fakeProvider) forwardRequest(id string, from *bufio.Reader, to io.Writer) error {
	req, err := http.ReadRequest(from)
	if err != nil {
		return err
	}
	address := mariasAddress
	if chosen := req.Header.Get("X-Real-Ip"); chosen != "" && p.bug == "believes X-Real-Ip" {
		address = chosen
	}
	ref, own := rand.Text(), http.Header{}
	p.mu.Lock()
	if p.bug == "remembers who had access" {
		p.peers[id+"\x00"+ref] = &v1alpha1.IdentifyPeerResponse{
			Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: p.access[address], Realm: "fake:realm",
		}
	}
	p.refs[id+"\x00"+ref] = address
	p.mu.Unlock()
	if err := p.forwardHeaders(own, ref); err != nil {
		return err
	}
	if p.bug != "passes on X-Client-Ip" {
		req.Header.Del("X-Client-Ip")
	}
	kept := req.Header.Values("X-Client-Ip")
	remoteaccess.StripForwardHeaders(req.Header)
	maps.Copy(req.Header, own)
	if len(kept) > 0 {
		req.Header["X-Client-Ip"] = kept
	}
	return req.Write(to)
}

func (p *fakeProvider) visit(ctx context.Context, id string, headers http.Header) error {
	conn, err := p.comeIn(ctx, id)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://photos.fake/", nil)
	if err != nil {
		return err
	}
	req.Header = headers.Clone()
	req.Close = true
	if err := req.Write(conn); err != nil {
		return err
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return err
	}
	return res.Body.Close()
}

func (p *fakeProvider) forwardHeaders(headers http.Header, peerRef string) error {
	return p.token.ForwardHeaders(headers, peerRef)
}

func (p *fakeProvider) verifyHeaders(headers http.Header) (string, bool) {
	return p.token.VerifyForwardHeaders(headers)
}
