package provider_test

import (
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/providers/wireguard/provider"
	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// A visitor writes our headers in every place where HTTP allows some.
func TestAVisitorCantAddOurHeaders(t *testing.T) {
	p, err := provider.New(provider.Config{DefaultEndpoint: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	client := startProviderServer(t, p)

	type seen struct{ header, trailer http.Header }
	requests := make(chan seen, 1)
	socket := filepath.Join(t.TempDir(), "gateway.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	gateway := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		requests <- seen{r.Header, r.Trailer}
	})}
	go func() { _ = gateway.Serve(ln) }()
	t.Cleanup(func() { _ = gateway.Close() })

	token := rand.Text()
	_, err = client.SetGatewayToken(t.Context(), &v1alpha1.SetGatewayTokenRequest{Token: token})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: `{}`}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Target: socket, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	device, err := client.MakeDevice(t.Context(), &v1alpha1.MakeDeviceRequest{Number: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SetDevices(t.Context(), &v1alpha1.SetDevicesRequest{Devices: []*v1alpha1.Device{
		{Subject: device.GetSubject(), Number: 1, PublicationIds: []string{"photos"}},
	}}); err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, waitForURLs(t, client, "photos"), io.MultiReader(strings.NewReader("body")))
	if err != nil {
		t.Fatal(err)
	}
	// Connection names headers that a proxy has to remove.
	req.Header.Set("Connection", remoteaccess.HeaderPeerRef+", "+remoteaccess.HeaderGatewayToken)
	req.Header["x_acasa_peer_ref"] = []string{"forged"}
	req.Header["Remote_User"] = []string{"forged"}
	req.Trailer = http.Header{remoteaccess.HeaderPeerRef: {"forged"}, "Remote-User": {"forged"}}
	res, err := newClientFromSettings(t, device.GetSettings()).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	got := <-requests
	if got.header.Get(remoteaccess.HeaderGatewayToken) != token || got.header.Get(remoteaccess.HeaderPeerRef) == "" {
		t.Error("the visitor removed the headers of the provider")
	}
	for place, h := range map[string]http.Header{"header": got.header, "trailer": got.trailer} {
		for name, values := range h {
			if strings.Contains(strings.Join(values, " "), "forged") {
				t.Errorf("%s %s comes from the visitor", place, name)
			}
		}
	}
}
