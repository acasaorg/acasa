package remoteaccess_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	ra "github.com/acasaorg/acasa/internal/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

func appIn(s ra.StatusSnapshot, id string) (ra.PublicationStatus, bool) {
	for _, app := range s.Publications {
		if app.ID == id {
			return app, true
		}
	}
	return ra.PublicationStatus{}, false
}

// The app may still be reachable, whatever the plugin shows.
func TestAFailedStopStaysVisible(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "plugin.sock")
	p := newBarePlugin("pangolin")
	stop := p.serve(t, socket)
	m := openPlugin(t, p, ra.Config{SocketPath: socket, ReconnectDelay: 5 * time.Millisecond})
	publishTo(t, m, "photos", privateNetwork, overHTTP)
	p.unpublish = func(context.Context, *v1alpha1.UnpublishRequest) error {
		return status.Error(codes.Unavailable, "no answer")
	}
	p.disconnect = func(context.Context) error { return status.Error(codes.Unavailable, "no answer") }

	if m.Unpublish(t.Context(), "photos") == nil {
		t.Error("Unpublish reported success")
	}
	still := func(when string) {
		t.Helper()
		if app, ok := appIn(m.Status(), "photos"); !ok || app.State != failed || app.ErrorCode != "unpublish_failed" {
			t.Errorf("%s: %+v, listed: %v", when, app, ok)
		}
	}
	still("at once")
	if signsIn(visit(t, m, p, "photos")) {
		t.Error("it still signs people in")
	}
	p.says(&v1alpha1.WatchStatusResponse{State: ready, Realm: "home2"})
	eventually(t, "the next status", func() bool { return m.Status().Realm == "home2" })
	still("after the plugin forgot it")

	if m.Disconnect(t.Context()) == nil {
		t.Error("Disconnect reported success")
	}
	p.says(&v1alpha1.WatchStatusResponse{State: v1alpha1.State_STATE_OFF, Realm: "home3"})
	eventually(t, "the next status", func() bool { return m.Status().Realm == "home3" })
	if s := m.Status(); s.State != failed || s.ErrorCode != "disconnect_failed" {
		t.Errorf("after a failed Disconnect: %v %q", s.State, s.ErrorCode)
	}

	stop()
	eventually(t, "the end of the connection", func() bool { return !m.Status().Connected })
	still("without a plugin")
	again := newBarePlugin("pangolin")
	again.serve(t, socket)
	eventually(t, "the new connection", func() bool { return m.Status().Connected && m.Status().Realm == "home" })
	still("after a restart of the plugin")
	if s := m.Status(); s.State != failed {
		t.Errorf("after a restart: %v", s.State)
	}

	if err := m.Unpublish(t.Context(), "photos"); err != nil {
		t.Fatal(err)
	}
	if err := m.Disconnect(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s := m.Status(); s.State == failed || len(s.Publications) != 0 {
		t.Errorf("after both worked: %+v", s)
	}
}

func TestStoppingWithoutAPluginIsAFailure(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "plugin.sock")
	p := newBarePlugin("pangolin")
	stop := p.serve(t, socket)
	m := openPlugin(t, p, ra.Config{SocketPath: socket, ReconnectDelay: 5 * time.Millisecond})
	publishTo(t, m, "photos", privateNetwork, overHTTP)
	stop()
	eventually(t, "the end of the connection", func() bool { return !m.Status().Connected })
	if m.Unpublish(t.Context(), "photos") == nil {
		t.Error("Unpublish reported success")
	}
	if app, ok := appIn(m.Status(), "photos"); !ok || app.State != failed {
		t.Errorf("got %+v, listed: %v", app, ok)
	}
}

// Nobody knows what a change did that didn't end well.
func TestAnUnfinishedPublishStaysVisible(t *testing.T) {
	p := newBarePlugin("pangolin")
	m := openPlugin(t, p, ra.Config{CallTimeout: 50 * time.Millisecond})
	p.publish = func(ctx context.Context, _ *v1alpha1.PublishRequest) error { <-ctx.Done(); return ctx.Err() }
	spec := ra.PublishSpec{ID: "photos", Name: "photos", Audience: internet, Protocol: overHTTP}
	if m.Publish(t.Context(), spec) == nil {
		t.Error("Publish reported success")
	}
	if app, ok := appIn(m.Status(), "photos"); !ok || app.State != failed || app.ErrorCode != "publish_failed" {
		t.Errorf("got %+v, listed: %v", app, ok)
	}
	p.publish = func(context.Context, *v1alpha1.PublishRequest) error {
		return status.Error(codes.FailedPrecondition, "off")
	}
	spec.ID = "refused"
	if m.Publish(t.Context(), spec) == nil {
		t.Error("Publish reported success")
	}
	if _, ok := appIn(m.Status(), "refused"); ok {
		t.Error("an app that was refused is listed")
	}
	if err := m.Unpublish(t.Context(), "photos"); err != nil {
		t.Fatal(err)
	}
	if _, ok := appIn(m.Status(), "photos"); ok {
		t.Error("listed after it was removed")
	}
}
