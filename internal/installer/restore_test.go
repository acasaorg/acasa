package installer

import (
	"testing"

	"github.com/acasaorg/acasa/internal/release"
)

func TestWhoIsAnAdminAfterARestore(t *testing.T) {
	type before = release.Before
	for name, c := range map[string]struct {
		now      []string
		waiting  bool
		restored []string
		before   *before
		kept     []string
		want     Admins
	}{
		"the same admin":                 {[]string{"ana"}, false, []string{"ana", "ion"}, nil, nil, Stay},
		"one of two":                     {[]string{"ana", "dan"}, false, []string{"dan"}, nil, nil, Stay},
		"a new server":                   {nil, true, []string{"ana"}, nil, nil, NewCode},
		"another server":                 {[]string{"dan"}, false, []string{"ana"}, nil, nil, Leave},
		"a backup without an admin":      {[]string{"ana"}, false, nil, nil, nil, Leave},
		"lost credentials":               {nil, false, []string{"ana"}, nil, nil, Leave},
		"undo, the admins had to go":     {[]string{"ana"}, false, []string{"dan"}, &before{State: true, Admins: "ready"}, []string{"eva"}, Return},
		"undo before anybody claimed it": {nil, true, []string{"dan"}, &before{State: true, Admins: "ready"}, []string{"eva"}, Return},
		"undo, they were damaged":        {[]string{"ana"}, false, []string{"ana"}, &before{State: true, Admins: "damaged"}, nil, Stay},
		"undo, damaged, other admins":    {[]string{"ana"}, false, []string{"dan"}, &before{State: true, Admins: "damaged"}, nil, Leave},
		"undo, the admins stayed":        {[]string{"ana"}, false, []string{"ana"}, &before{Admins: "ready"}, nil, Stay},
		"undo a new server":              {[]string{"ana"}, false, nil, &before{State: true, Admins: "waiting"}, nil, Leave},
		"undo to a server without owner": {[]string{"ana"}, false, nil, &before{Admins: "waiting"}, nil, Leave},
	} {
		r := Restore{admins: c.now, waiting: c.waiting, kept: c.kept}
		if got := r.Plan(c.restored, c.before); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}
