// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess_test

import (
	"net"
	"net/http"
	"testing"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	"github.com/acasaorg/acasa/sdk/remoteaccess/conformance"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

func runConformance(t *testing.T, opts fakeOptions, bug string) {
	t.Helper()
	var fake *fakeProvider // of the test that runs now
	conformance.Run(t, func(*testing.T) remoteaccess.Provider {
		fake = newFakeProvider(opts)
		fake.bug = bug
		return fake
	}, &conformance.Guests{
		Visit: func(t *testing.T, _ *remoteaccess.Client, id string, headers http.Header) error {
			t.Helper()
			switch _, address := headers["X-Real-Ip"]; {
			case bug == "Visit forgets the headers":
				headers = http.Header{}
			case bug == "Visit fails with X-Real-Ip" && address:
				return errBroken
			}
			return fake.visit(t.Context(), id, mariasPhone, headers)
		},
		Dial: func(t *testing.T, _ *remoteaccess.Client, id string) (net.Conn, error) {
			t.Helper()
			return fake.comeIn(t.Context(), id, mariasPhone)
		},
		Revoke: func(*testing.T, *remoteaccess.Client) {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			delete(fake.access, mariasPhone)
		},
		OtherAddress: mariasLaptop,
		VisitOther: func(t *testing.T, _ *remoteaccess.Client, id string) error {
			t.Helper()
			address := mariasLaptop
			switch bug {
			case "OtherAddress has no access":
				address = "100.64.0.99"
			case "OtherAddress belongs to Eve":
				address = "100.64.0.3"
				fake.mu.Lock()
				fake.access[address] = "1002"
				fake.mu.Unlock()
			}
			return fake.visit(t.Context(), id, address, http.Header{})
		},
		Break:      func(*testing.T) func() { return fake.trouble(&fake.broken) },
		LoseAnswer: func(*testing.T) func() { return fake.trouble(&fake.loses) },
		Exists: func(_ *testing.T, id string) bool {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			return fake.resources[id]
		},
		LocalAddress: func(_ *testing.T, id string) string {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			return fake.ports[id].Addr().String()
		},
	})
}

// trouble turns one kind of trouble with the network on, until repair.
func (p *fakeProvider) trouble(kind *bool) (repair func()) {
	set := func(on bool) {
		p.mu.Lock()
		defer p.mu.Unlock()
		*kind = on
	}
	set(true)
	return func() { set(false) }
}

func TestContractFullFake(t *testing.T) {
	runConformance(t, fakeOptions{managesDevices: true}, "")
}

func TestContractPrivateOnlyFake(t *testing.T) {
	runConformance(t, fakeOptions{
		audiences: []v1alpha1.Audience{
			v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
		},
		protocols: []v1alpha1.Protocol{
			v1alpha1.Protocol_PROTOCOL_HTTP,
		},
		managesDevices: false,
	}, "")
}
