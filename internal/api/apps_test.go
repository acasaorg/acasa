package api

import (
	"net/netip"
	"testing"
)

func TestGivingAnApp(t *testing.T) {
	s, ana, ion, _ := family(t)
	if _, err := s.routes.Apps.Add(t.Context(), "photos", netip.MustParseAddrPort("127.0.0.1:9")); err != nil {
		t.Fatal(err)
	}
	me := s.send(request{method: "GET", path: "/api/v1/session", token: ion}).json["id"].(string)
	lists := func(token, want string) {
		t.Helper()
		if a := s.send(request{method: "GET", path: "/api/v1/apps", token: token}); a.Code != 200 || (a.Body.String() == "[]") != (want == "") {
			t.Errorf("got %d %s, want %q", a.Code, a.Body, want)
		}
	}
	lists(ana, "photos")
	lists(ion, "")

	person := "/api/v1/apps/photos/people/" + me
	s.want(s.send(request{method: "PUT", path: person, token: ana}), 204, "")
	s.want(s.send(request{method: "PUT", path: person, token: ana}), 204, "") // twice is fine
	lists(ion, "photos")
	if a := s.send(request{method: "GET", path: "/api/v1/apps/photos/people", token: ana}); a.Body.String() != `["`+me+`"]` {
		t.Error(a.Body)
	}
	s.want(s.send(request{method: "DELETE", path: person, token: ana}), 204, "")
	lists(ion, "")

	s.want(s.send(request{method: "PUT", path: "/api/v1/apps/photos/people/nobody", token: ana}), 404, "not_found")
	s.want(s.send(request{method: "PUT", path: "/api/v1/apps/nothing/people/" + me, token: ana}), 404, "not_found")
	s.want(s.send(request{method: "GET", path: "/api/v1/apps/nothing/people", token: ana}), 404, "not_found")
}
