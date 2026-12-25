// SPDX-License-Identifier: Apache-2.0

package remoteaccess_test

import (
	"net/http"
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
