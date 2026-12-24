package accounts

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

const tailnet = "tailscale.com"

func maria() Peer {
	return Peer{Provider: "tailscale", Realm: tailnet, Subject: "1001", Kind: User, Name: "Maria", Email: "maria@example.com"}
}

// open is a claimed server on which signing in through Tailscale is on.
func open(t *testing.T, people NewPeople) *server {
	t.Helper()
	s := claimed(t)
	s.choose(NetworkProvider{Provider: "tailscale", Enabled: true, NewPeople: people, Realm: tailnet}, false)
	return s
}

func (s *server) choose(p NetworkProvider, same bool) {
	s.t.Helper()
	s.ok(s.SetNetworkProvider(s.t.Context(), p, same))
}

func (s *server) enter(p Peer) (string, error) { return s.SignInPeer(s.t.Context(), p, phone) }

// inside signs a peer in and returns the token and the account.
func (s *server) inside(p Peer) (string, Account) {
	s.t.Helper()
	token, err := s.enter(p)
	s.ok(err)
	session, err := s.AuthenticatePeer(s.t.Context(), token, p)
	s.ok(err)
	return token, session.Account
}

func (s *server) still(token string, p Peer) error {
	_, err := s.AuthenticatePeer(s.t.Context(), token, p)
	return err
}

func TestNetworkSignInIsOffUntilAnAdminChooses(t *testing.T) {
	s := claimed(t)
	_, err := s.enter(maria())
	s.want(ErrNetworkOff, err)
	_, err = s.WhoIsPeer(t.Context(), maria())
	s.want(ErrNetworkOff, err)

	// One provider doesn't open another.
	s.choose(NetworkProvider{Provider: "netbird", Enabled: true, NewPeople: LetIn, Realm: "home"}, false)
	_, err = s.enter(maria())
	s.want(ErrNetworkOff, err)

	for _, bad := range []NetworkProvider{
		{Provider: "password", NewPeople: LetIn, Realm: tailnet},
		{Provider: "Tail scale", NewPeople: LetIn, Realm: tailnet},
		{Provider: "tailscale", NewPeople: "everybody", Realm: tailnet},
		{Provider: "tailscale", NewPeople: LetIn},
		{Provider: "tailscale", NewPeople: LetIn, Realm: "two words"},
	} {
		s.want(ErrBadChoice, s.SetNetworkProvider(t.Context(), bad, false))
	}
}

func TestLetIn(t *testing.T) {
	s := open(t, LetIn)
	_, err := s.WhoIsPeer(t.Context(), maria())
	s.want(ErrNotFound, err)
	token, a := s.inside(maria())
	if a.Name != "Maria" || a.Role != Member || a.MustChangePassword {
		t.Errorf("got %+v", a)
	}
	// The same person comes back to the same account, also after a new name.
	renamed := maria()
	renamed.Name, renamed.Email = "Ana", "ana@example.com"
	if _, again := s.inside(renamed); again.ID != a.ID || again.Name != "Maria" {
		t.Errorf("got %+v, want the account of Maria", again)
	}
	if who, err := s.WhoIsPeer(t.Context(), renamed); err != nil || who.ID != a.ID {
		t.Errorf("got %+v and %v", who, err)
	}
	// Nobody can sign in to it with a password.
	s.want(ErrWrongPassword, s.signIn("Maria", ""))
	s.ok(s.still(token, maria()))
}

func TestANameFromOutsideNeverLeadsToAnAccount(t *testing.T) {
	s := open(t, LetIn)
	for i, name := range []string{"Ana", "ana", " ANA ", "Ana 2", "", "\u202e", strings.Repeat("ț", 200), "password"} {
		p := maria()
		p.Subject, p.Name = fmt.Sprint(2000+i), name
		_, a := s.inside(p)
		if a.Role != Member || a.Name == "Ana" || a.Name == "" {
			t.Errorf("%q became %+v", name, a)
		}
	}
	s.ok(s.signIn("Ana", anaPassword))
}

func TestOnlyAPermanentIDSignsIn(t *testing.T) {
	s := open(t, LetIn)
	for name, change := range map[string]func(*Peer){
		"no ID":            func(p *Peer) { p.Subject = "" },
		"the ID 0":         func(p *Peer) { p.Subject = "0" },
		"no realm":         func(p *Peer) { p.Realm = "" },
		"only a name":      func(p *Peer) { p.Kind = "name_only" },
		"no kind":          func(p *Peer) { p.Kind = "" },
		"a space":          func(p *Peer) { p.Subject = "1 2" },
		"a space in realm": func(p *Peer) { p.Realm = "a b" },
		"a very long ID":   func(p *Peer) { p.Subject = strings.Repeat("1", 1000) },
		"passwords":        func(p *Peer) { p.Provider = "password" },
	} {
		p := maria()
		change(&p)
		if _, err := s.enter(p); !errors.Is(err, ErrNoIdentity) {
			t.Errorf("%s: got %v, want %v", name, err, ErrNoIdentity)
		}
	}
	// A device is no person, so it has to wait even where people come in.
	tv := Peer{Provider: "tailscale", Realm: tailnet, Subject: "tv", Kind: Device, Name: "TV"}
	_, err := s.enter(tv)
	s.want(ErrWaitForAdmin, err)
}

func TestASessionWorksOnlyForItsPersonAndProvider(t *testing.T) {
	s := open(t, LetIn)
	s.choose(NetworkProvider{Provider: "netbird", Enabled: true, NewPeople: LetIn, Realm: tailnet}, false)
	token, _ := s.inside(maria())

	_, err := s.Authenticate(t.Context(), token)
	s.want(ErrSignedOut, err) // at home, without the provider
	ion, elsewhere, nobody := maria(), maria(), maria()
	ion.Subject = "1002"
	elsewhere.Provider = "netbird"
	nobody.Subject = ""
	s.inside(ion)
	s.inside(elsewhere)
	for _, p := range []Peer{ion, elsewhere, nobody} {
		s.want(ErrSignedOut, s.still(token, p))
	}
	s.ok(s.still(token, maria()))

	// A session with a password works with and without a provider.
	mine, _ := s.session("Ana", anaPassword)
	s.ok(s.still(mine, maria()))
	_, err = s.Authenticate(t.Context(), mine)
	s.ok(err)
}

func TestTurningItOffEndsSessions(t *testing.T) {
	s := open(t, LetIn)
	token, a := s.inside(maria())
	s.choose(NetworkProvider{Provider: "tailscale", NewPeople: LetIn, Realm: tailnet}, false)
	s.want(ErrSignedOut, s.still(token, maria()))
	_, err := s.enter(maria())
	s.want(ErrNetworkOff, err)

	s.choose(NetworkProvider{Provider: "tailscale", Enabled: true, NewPeople: Refuse, Realm: tailnet}, false)
	s.want(ErrSignedOut, s.still(token, maria())) // an old session never comes back
	if _, again := s.inside(maria()); again.ID != a.ID {
		t.Error("she got another account")
	}
}

func TestARebuiltNetworkSignsNobodyIn(t *testing.T) {
	s := claimed(t)
	first := NetworkProvider{Provider: "headscale", Enabled: true, NewPeople: LetIn, Realm: "old"}
	s.choose(first, false)
	old := Peer{Provider: "headscale", Realm: "old", Subject: "1", Kind: User, Name: "Maria"}
	token, a := s.inside(old)

	stranger := old
	stranger.Realm, stranger.Name = "new", "Stranger"
	_, err := s.enter(stranger)
	s.want(ErrNetworkChanged, err)
	s.want(ErrSignedOut, s.still(token, stranger))

	second := first
	second.Realm = "new"
	s.choose(second, false)
	if _, got := s.inside(stranger); got.ID == a.ID {
		t.Fatal("user 1 of the new network is user 1 of the old one")
	}
	s.want(ErrSignedOut, s.still(token, old))
	_, err = s.enter(old)
	s.want(ErrNetworkChanged, err)
}

func TestTheSameNetworkWithANewRealm(t *testing.T) {
	s := claimed(t)
	choice := NetworkProvider{Provider: "headscale", Enabled: true, NewPeople: Ask, Realm: "old"}
	s.choose(choice, false)
	p := Peer{Provider: "headscale", Realm: "old", Subject: "1", Kind: User, Name: "Maria"}
	_, err := s.enter(p)
	s.want(ErrWaitForAdmin, err)
	a, err := s.AcceptVisitor(t.Context(), "headscale", p.id(), "")
	s.ok(err)
	refused := Peer{Provider: "headscale", Realm: "old", Subject: "2", Kind: User}
	_, err = s.enter(refused)
	s.want(ErrWaitForAdmin, err)
	s.ok(s.RefuseVisitor(t.Context(), "headscale", refused.id()))
	token, _ := s.inside(p)

	choice.Realm = "newer"
	s.choose(choice, true)
	s.want(ErrSignedOut, s.still(token, p))
	p.Realm, refused.Realm = "newer", "newer"
	if _, got := s.inside(p); got.ID != a.ID {
		t.Error("she lost her account")
	}
	_, err = s.enter(refused)
	s.want(ErrNotInvited, err)
}

func TestAnIDThatPassedToSomebodyElse(t *testing.T) {
	for _, now := range []string{"thief", ""} {
		s := open(t, LetIn)
		p := maria()
		p.MustMatch = "maria"
		token, a := s.inside(p)
		p.MustMatch, p.Name = now, "Thief"
		s.want(ErrSignedOut, s.still(token, p))
		_, err := s.WhoIsPeer(t.Context(), p)
		s.want(ErrIdentityChanged, err)
		_, err = s.enter(p)
		s.want(ErrWaitForAdmin, err) // although new people come in
		got, err := s.AcceptVisitor(t.Context(), p.Provider, p.id(), "")
		s.ok(err)
		if got.ID == a.ID {
			t.Error("got the account of Maria")
		}
		if _, inside := s.inside(p); inside.ID != got.ID {
			t.Errorf("got %+v, want %+v", inside, got)
		}
		s.want(ErrSignedOut, s.still(token, p))
	}
}

func TestAsk(t *testing.T) {
	s := open(t, Ask)
	for range 2 {
		_, err := s.enter(maria())
		s.want(ErrWaitForAdmin, err)
	}
	_, err := s.WhoIsPeer(t.Context(), maria())
	s.want(ErrWaitForAdmin, err)
	list, err := s.Visitors(t.Context())
	s.ok(err)
	if len(list) != 1 || list[0].Email != "maria@example.com" || list[0].Refused || list[0].Kind != User {
		t.Fatalf("got %+v", list)
	}

	s.ok(s.RefuseVisitor(t.Context(), "tailscale", list[0].ID))
	for _, people := range []NewPeople{Ask, LetIn, Refuse} {
		s.choose(NetworkProvider{Provider: "tailscale", Enabled: true, NewPeople: people, Realm: tailnet}, false)
		_, err = s.enter(maria())
		s.want(ErrNotInvited, err)
		_, err = s.WhoIsPeer(t.Context(), maria())
		s.want(ErrNotInvited, err)
	}
	a, err := s.AcceptVisitor(t.Context(), "tailscale", list[0].ID, "")
	s.ok(err)
	if _, got := s.inside(maria()); got.ID != a.ID {
		t.Errorf("got %+v, want %+v", got, a)
	}
	if list, err := s.Visitors(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("got %+v and %v", list, err)
	}
	_, err = s.AcceptVisitor(t.Context(), "tailscale", list[0].ID, "")
	s.want(ErrNotFound, err)
}

func TestAtMostTwentyWait(t *testing.T) {
	s := open(t, Ask)
	for i := range maxWaiting + 5 {
		p := maria()
		p.Subject = fmt.Sprint(3000 + i)
		_, err := s.enter(p)
		if i < maxWaiting {
			s.want(ErrWaitForAdmin, err)
		} else {
			s.want(ErrTooManyWaiting, err)
		}
	}
	first := maria()
	first.Subject = "3000"
	_, err := s.enter(first) // still waits
	s.want(ErrWaitForAdmin, err)
}

func TestARemovedPersonStaysOut(t *testing.T) {
	s := open(t, LetIn)
	token, a := s.inside(maria())
	s.ok(s.DeleteMember(t.Context(), a.ID))
	s.want(ErrSignedOut, s.still(token, maria()))
	_, err := s.enter(maria())
	s.want(ErrNotInvited, err)
	s.ok(s.ForgetVisitor(t.Context(), "tailscale", maria().id()))
	s.inside(maria())
}

func TestAnAdminCantLinkAnAccountWithAPassword(t *testing.T) {
	s := open(t, Ask)
	ion, err := s.CreateMember(t.Context(), "Ion", home, ionPassword)
	s.ok(err)
	_, ana := s.session("Ana", anaPassword)
	_, err = s.enter(maria())
	s.want(ErrWaitForAdmin, err)
	for _, account := range []string{ion.ID, ana.Account.ID} {
		_, err = s.AcceptVisitor(t.Context(), "tailscale", maria().id(), account)
		s.want(ErrOwnerMustLink, err)
	}
	_, err = s.AcceptVisitor(t.Context(), "tailscale", maria().id(), "nobody")
	s.want(ErrNotFound, err)

	// A second device goes to an account without a password.
	a, err := s.AcceptVisitor(t.Context(), "tailscale", maria().id(), "")
	s.ok(err)
	tablet := Peer{Provider: "tailscale", Realm: tailnet, Subject: "tablet", Kind: Device}
	_, err = s.enter(tablet)
	s.want(ErrWaitForAdmin, err)
	_, err = s.AcceptVisitor(t.Context(), "tailscale", tablet.id(), a.ID)
	s.ok(err)
	if _, got := s.inside(tablet); got.ID != a.ID {
		t.Errorf("got %+v", got)
	}
}

func TestLinkingNeedsThePassword(t *testing.T) {
	s := open(t, Refuse)
	_, ana := s.session("Ana", anaPassword)
	s.want(ErrWrongPassword, s.LinkPeer(t.Context(), ana, maria(), home, otherPassword))
	_, err := s.enter(maria())
	s.want(ErrNotInvited, err)

	s.ok(s.LinkPeer(t.Context(), ana, maria(), home, anaPassword))
	token, a := s.inside(maria())
	if a.ID != ana.Account.ID || a.Role != Admin {
		t.Errorf("got %+v", a)
	}

	// Somebody else can't take it over with their own password.
	_, err = s.CreateMember(t.Context(), "Ion", home, ionPassword)
	s.ok(err)
	_, ion := s.session("Ion", ionPassword)
	s.want(ErrLinkedElsewhere, s.LinkPeer(t.Context(), ion, maria(), home, ionPassword))

	list, err := s.NetworkIdentities(t.Context(), a.ID)
	s.ok(err)
	if len(list) != 1 || list[0].Name != "Maria" {
		t.Fatalf("got %+v", list)
	}
	s.want(ErrNotFound, s.UnlinkIdentity(t.Context(), ion.Account.ID, "tailscale", list[0].ID))
	s.want(ErrNotFound, s.UnlinkIdentity(t.Context(), a.ID, "password", a.ID))
	s.ok(s.UnlinkIdentity(t.Context(), a.ID, "tailscale", list[0].ID))
	s.want(ErrSignedOut, s.still(token, maria()))
	s.ok(s.signIn("Ana", anaPassword))
}

func TestTheLastWayInStays(t *testing.T) {
	s := open(t, LetIn)
	token, a := s.inside(maria())
	s.want(ErrLastWayIn, s.UnlinkIdentity(t.Context(), a.ID, "tailscale", maria().id()))
	s.ok(s.still(token, maria()))
	s.ok(s.SetFirstPassword(t.Context(), a.ID, home, otherPassword))
	s.ok(s.UnlinkIdentity(t.Context(), a.ID, "tailscale", maria().id()))
}

func TestAResetAlsoEndsTheLinksOfTheOldAdmin(t *testing.T) {
	s := open(t, Refuse)
	_, ana := s.session("Ana", anaPassword)
	s.ok(s.LinkPeer(t.Context(), ana, maria(), home, anaPassword))
	token, _ := s.inside(maria())

	// Her own new password changes nothing about it.
	s.ok(s.ChangePassword(t.Context(), ana, home, anaPassword, otherPassword))
	s.want(ErrSignedOut, s.still(token, maria())) // like all other sessions
	token, _ = s.inside(maria())

	s.reset()
	s.ok(s.syncAdmins(t.Context()))
	s.want(ErrSignedOut, s.still(token, maria()))
	_, err := s.enter(maria())
	s.want(ErrNotInvited, err)
}
