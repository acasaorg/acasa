// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// gateProvider reports each call, and holds it until the test lets it go on.
type gateProvider struct {
	Provider
	entered chan string
	leave   chan struct{}
}

func (*gateProvider) GetCapabilities(context.Context, *v1alpha1.GetCapabilitiesRequest) (*v1alpha1.GetCapabilitiesResponse, error) {
	return &v1alpha1.GetCapabilitiesResponse{
		Provider:  "gate",
		Audiences: []v1alpha1.Audience{v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK, v1alpha1.Audience_AUDIENCE_INTERNET},
		Protocols: []v1alpha1.Protocol{v1alpha1.Protocol_PROTOCOL_HTTP},
	}, nil
}

func (p *gateProvider) Publish(_ context.Context, req *v1alpha1.PublishRequest) (*v1alpha1.PublishResponse, error) {
	p.entered <- "publish " + req.GetId()
	<-p.leave
	return &v1alpha1.PublishResponse{}, nil
}

func (p *gateProvider) Unpublish(_ context.Context, req *v1alpha1.UnpublishRequest) (*v1alpha1.UnpublishResponse, error) {
	p.entered <- "unpublish " + req.GetId()
	return &v1alpha1.UnpublishResponse{}, nil
}

func newGate() (*gateProvider, *server) {
	p := &gateProvider{entered: make(chan string, 10), leave: make(chan struct{})}
	return p, newServer(p)
}

func startPublish(ctx context.Context, s *server, id string, audience v1alpha1.Audience) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := s.Publish(ctx, &v1alpha1.PublishRequest{Id: id, Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: audience})
		done <- err
	}()
	return done
}

func startUnpublish(ctx context.Context, s *server, id string) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := s.Unpublish(ctx, &v1alpha1.UnpublishRequest{Id: id})
		done <- err
	}()
	return done
}

func within[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("%s takes too long", what)
		panic("unreachable")
	}
}

// Whoever gave up must not find the app open, or gone, later.
func TestACancelledCallNeverReachesTheProvider(t *testing.T) {
	for name, start := range map[string]func(context.Context, *server) <-chan error{
		"publish": func(ctx context.Context, s *server) <-chan error {
			return startPublish(ctx, s, "photos", v1alpha1.Audience_AUDIENCE_INTERNET)
		},
		"unpublish": func(ctx context.Context, s *server) <-chan error { return startUnpublish(ctx, s, "photos") },
	} {
		t.Run(name, func(t *testing.T) {
			p, s := newGate()
			first := startPublish(t.Context(), s, "photos", v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK)
			within(t, p.entered, "the first call")
			ctx, cancel := context.WithCancel(t.Context())
			second := start(ctx, s)
			cancel()
			close(p.leave)
			if err := within(t, first, "the first call"); err != nil {
				t.Fatal(err)
			}
			if err := within(t, second, "the cancelled call"); status.Code(err) != codes.Canceled && !errors.Is(err, context.Canceled) {
				t.Errorf("the cancelled call returned %v", err)
			}
			if len(p.entered) != 0 {
				t.Errorf("the provider still got %q", <-p.entered)
			}
			if len(s.changing) != 0 {
				t.Errorf("%d locks are left", len(s.changing))
			}
		})
	}
}

// Otherwise the SDK could note the audience of one call, and the provider have
// that of the other.
func TestOneAppChangesOneAtATime(t *testing.T) {
	p, s := newGate()
	first := startPublish(t.Context(), s, "photos", v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK)
	within(t, p.entered, "the first call")
	second := startPublish(t.Context(), s, "photos", v1alpha1.Audience_AUDIENCE_INTERNET)
	select {
	case <-p.entered:
		t.Error("the provider changes one app twice at the same time")
	case <-time.After(100 * time.Millisecond):
	}
	close(p.leave)
	for _, done := range []<-chan error{first, second} {
		if err := within(t, done, "publishing"); err != nil {
			t.Fatal(err)
		}
	}
	if pub, _ := s.published("photos"); pub.audience != v1alpha1.Audience_AUDIENCE_INTERNET {
		t.Errorf("the last audience is %v", pub.audience)
	}
	if len(s.changing) != 0 {
		t.Errorf("%d locks are left", len(s.changing))
	}
}

func TestASlowAppDoesntBlockAnother(t *testing.T) {
	p, s := newGate()
	slow := startPublish(t.Context(), s, "photos", v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK)
	within(t, p.entered, "publishing")
	if err := within(t, startUnpublish(t.Context(), s, "notes"), "unpublishing another app"); err != nil {
		t.Error(err)
	}
	close(p.leave)
	if err := within(t, slow, "publishing"); err != nil {
		t.Error(err)
	}
}
