// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
)

// Many app servers (CGI, WSGI, PHP) read Remote_User and Remote-User as one.
func TestHeadersWithUnderscoresAreStripped(t *testing.T) {
	h := http.Header{
		"Remote_user": {"admin"}, "X_forwarded_for": {"203.0.113.1"}, "X_acasa_peer_ref": {"x"},
		"X-Real_ip": {"x"}, "X_Acasa-Gateway_Token": {"x"}, "Content_type": {"kept"},
	}
	remoteaccess.StripForwardHeaders(h)
	if len(h) != 1 || h["Content_type"] == nil {
		t.Fatalf("left: %v", h)
	}
}

// The names in which other proxies say where a visitor is.
func TestAddressesFromOtherProxiesAreStripped(t *testing.T) {
	h := http.Header{"X-Cluster-Id": {"kept"}}
	names := remoteaccess.VisitorAddressHeaders()
	for _, name := range append(names,
		"X-Real-IP", "X-Client-IP", "True-Client-IP", "X-Cluster-Client-IP", "Fastly-Client-IP",
		"Forwarded-For", "CF-Connecting-IP", "CF-Connecting-IPv6", "X-Original-Forwarded-For",
		"X-Forwarded-For", "Forwarded", "X-Envoy-External-Address", "X_Forwarded_Host",
	) {
		h.Set(name, "203.0.113.1")
		if !remoteaccess.IsVisitorAddressHeader(name) {
			t.Errorf("%s isn't known", name)
		}
	}
	h["fastly_client_ip"] = []string{"203.0.113.1"}
	remoteaccess.StripForwardHeaders(h)
	if len(h) != 1 || h.Get("X-Cluster-Id") == "" {
		t.Errorf("left: %v", h)
	}
}

func TestTheGatewayTokenIsNeverPrinted(t *testing.T) {
	const secret = "hunter2"
	holder := struct{ token remoteaccess.GatewayToken }{}
	if err := holder.token.Set(secret); err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%q", "%d"} {
		for _, text := range []string{fmt.Sprintf(verb, &holder.token), fmt.Sprintf(verb, &holder)} {
			for _, form := range []string{secret, fmt.Sprintf("%x", secret), "104 117 110", "0x68, 0x75"} {
				if strings.Contains(text, form) {
					t.Errorf("%s shows the token: %s", verb, text)
				}
			}
		}
	}
}
