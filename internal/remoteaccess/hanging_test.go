package remoteaccess_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	ra "github.com/acasaorg/acasa/internal/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

func TestAHangingCallDoesntBlockTheOthers(t *testing.T) {
	p := newBarePlugin("pangolin")
	m := openPlugin(t, p, ra.Config{CallTimeout: time.Minute})
	begun := make(chan struct{})
	p.publish = func(ctx context.Context, req *v1alpha1.PublishRequest) error {
		if req.GetId() == "stuck" {
			close(begun)
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	ctx, giveUp := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- m.Publish(ctx, ra.PublishSpec{ID: "stuck", Name: "stuck", Audience: internet, Protocol: overHTTP})
	}()
	<-begun
	soon, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for name, call := range map[string]func() error{
		"Publish": func() error {
			return m.Publish(soon, ra.PublishSpec{ID: "b", Name: "b", Audience: internet, Protocol: overHTTP})
		},
		"Unpublish":  func() error { return m.Unpublish(soon, "c") },
		"Connect":    func() error { return m.Connect(soon, "{}") },
		"Disconnect": func() error { return m.Disconnect(soon) },
	} {
		if err := call(); err != nil {
			t.Errorf("%s while another app hangs: %v", name, err)
		}
	}
	short, cancelShort := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancelShort()
	if m.Unpublish(short, "stuck") == nil {
		t.Error("two changes of one app ran at the same time")
	}
	giveUp()
	if <-done == nil {
		t.Error("the call that was given up reported success")
	}
}

func TestEachCallHasATimeLimit(t *testing.T) {
	p := newBarePlugin("pangolin")
	m := openPlugin(t, p, ra.Config{CallTimeout: 50 * time.Millisecond})
	hang := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	p.publish = func(ctx context.Context, _ *v1alpha1.PublishRequest) error { return hang(ctx) }
	p.unpublish = func(ctx context.Context, _ *v1alpha1.UnpublishRequest) error { return hang(ctx) }
	p.disconnect = hang
	for name, call := range map[string]func(context.Context) error{
		"Publish": func(ctx context.Context) error {
			return m.Publish(ctx, ra.PublishSpec{ID: "a", Name: "a", Audience: internet, Protocol: overHTTP})
		},
		"Unpublish":  func(ctx context.Context) error { return m.Unpublish(ctx, "b") },
		"Disconnect": m.Disconnect,
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		begin := time.Now()
		if call(ctx) == nil {
			t.Errorf("%s reported success", name)
		}
		if time.Since(begin) > 2*time.Second {
			t.Errorf("%s never ended by itself", name)
		}
		cancel()
	}
}

func TestOpenAndReconnectKeepToTheirTimeLimit(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "plugin.sock")
	p := newBarePlugin("pangolin")
	stop := p.serve(t, socket)
	cfg := ra.Config{SocketPath: socket, Provider: "pangolin", ConnectTimeout: 50 * time.Millisecond, ReconnectDelay: 5 * time.Millisecond}
	m := openPlugin(t, p, cfg)
	stop()

	stuck := newBarePlugin("pangolin")
	asked := make(chan struct{}, 64)
	stuck.capabilities = func(ctx context.Context) { asked <- struct{}{}; <-ctx.Done() }
	stop = stuck.serve(t, socket)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	begin := time.Now()
	if other, err := ra.Open(ctx, cfg); err == nil {
		_ = other.Close()
		t.Error("opened a plugin that never answers")
	}
	if time.Since(begin) > 2*time.Second {
		t.Error("Open never ended by itself")
	}
	for range 3 { // so the manager gave up and tried again
		select {
		case <-asked:
		case <-time.After(5 * time.Second):
			t.Fatal("no other try")
		}
	}
	stop()
	newBarePlugin("pangolin").serve(t, socket)
	eventually(t, "a plugin that answers again", func() bool { return m.Status().State == ready })
}
