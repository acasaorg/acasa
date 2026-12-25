// SPDX-License-Identifier: Apache-2.0

package remoteaccess_test

import (
	"testing"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	"github.com/acasaorg/acasa/sdk/remoteaccess/conformance"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

func TestContractFullFake(t *testing.T) {
	conformance.Run(t, func(*testing.T) remoteaccess.Provider {
		return newFakeProvider(fakeOptions{managesDevices: true})
	})
}

func TestContractPrivateOnlyFake(t *testing.T) {
	conformance.Run(t, func(*testing.T) remoteaccess.Provider {
		return newFakeProvider(fakeOptions{
			audiences: []v1alpha1.Audience{
				v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
			},
			protocols: []v1alpha1.Protocol{
				v1alpha1.Protocol_PROTOCOL_HTTP,
			},
			managesDevices: false,
		})
	})
}
