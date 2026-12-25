package accounts

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/accounts/store"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/password"
)

const tailnet = "tailscale.com"

func maria() Peer {
	return Peer{Provider: "tailscale", Realm: tailnet, Subject: "1001", Kind: User, Name: "Maria", Email: "maria@example.com"}
}

// open is a claimed server on which signing in through Tailscale is on.
func open(t *testing.T, people NewPeople) *server {
	t.Helper()
	s := claimed(t)
	s.choose(NetworkProvider{Provider: "tailscale", Enabled: true, NewPeople: people, Realm: tailnet})
	return s
}

func (s *server) choose(p NetworkProvider) {
	s.t.Helper()
	s.ok(s.SetNetworkProvider(s.t.Context(), p, ""))
}

// revision is what an admin sees now.
func (s *server) revision(p Peer) string {
	s.t.Helper()
	list, err := s.Visitors(s.t.Context())
	s.ok(err)
	for _, v := range list {
		if v.Provider == p.Provider && v.ID == p.id() {
			return v.Revision
		}
	}
	return "nobody"
}

func (s *server) accept(p Peer, account string) (Account, error) {
	s.t.Helper()
	return s.AcceptVisitor(s.t.Context(), p.Provider, p.id(), s.revision(p), account)
}

func (s *server) refuse(p Peer) error {
	s.t.Helper()
	return s.RefuseVisitor(s.t.Context(), p.Provider, p.id(), s.revision(p))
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
	s.choose(NetworkProvider{Provider: "netbird", Enabled: true, NewPeople: LetIn, Realm: "home"})
	_, err = s.enter(maria())
	s.want(ErrNetworkOff, err)

	for _, bad := range []NetworkProvider{
		{Provider: "password", NewPeople: LetIn, Realm: tailnet},
		{Provider: "Tail scale", NewPeople: LetIn, Realm: tailnet},
		{Provider: "tailscale", NewPeople: "everybody", Realm: tailnet},
		{Provider: "tailscale", NewPeople: LetIn},
		{Provider: "tailscale", NewPeople: LetIn, Realm: "two words"},
	} {
		s.want(ErrBadChoice, s.SetNetworkProvider(t.Context(), bad, ""))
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
		"an address":       func(p *Peer) { p.Subject = "somebody@example.com" },
		"their address":    func(p *Peer) { p.Subject, p.Email = "Maria.Pop", " maria.pop" },
		"their name":       func(p *Peer) { p.Subject, p.Name = "Maria", "maria " },
		"passwords":        func(p *Peer) { p.Provider = "password" },
		"a hidden letter":  func(p *Peer) { p.MustMatch = "maria\u200b" },
	} {
		p := maria()
		change(&p)
		if _, err := s.enter(p); !errors.Is(err, ErrNoIdentity) {
			t.Errorf("%s: got %v, want %v", name, err, ErrNoIdentity)
		}
	}
	// A device is no person, so it has to wait even where people come in.
	tv := Peer{Provider: "tailscale", Realm: tailnet, Subject: "tv-key", Kind: Device, Name: "TV"}
	_, err := s.enter(tv)
	s.want(ErrWaitForAdmin, err)
}

func TestASessionWorksOnlyForItsPersonAndProvider(t *testing.T) {
	s := open(t, LetIn)
	s.choose(NetworkProvider{Provider: "netbird", Enabled: true, NewPeople: LetIn, Realm: tailnet})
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
	s.choose(NetworkProvider{Provider: "tailscale", NewPeople: LetIn, Realm: tailnet})
	s.want(ErrSignedOut, s.still(token, maria()))
	_, err := s.enter(maria())
	s.want(ErrNetworkOff, err)

	s.choose(NetworkProvider{Provider: "tailscale", Enabled: true, NewPeople: Refuse, Realm: tailnet})
	s.want(ErrSignedOut, s.still(token, maria())) // an old session never comes back
	if _, again := s.inside(maria()); again.ID != a.ID {
		t.Error("she got another account")
	}
}

func TestARebuiltNetworkSignsNobodyIn(t *testing.T) {
	s := claimed(t)
	first := NetworkProvider{Provider: "headscale", Enabled: true, NewPeople: LetIn, Realm: "old"}
	s.choose(first)
	old := Peer{Provider: "headscale", Realm: "old", Subject: "1", Kind: User, Name: "Maria"}
	token, a := s.inside(old)

	stranger := old
	stranger.Realm, stranger.Name = "new", "Stranger"
	_, err := s.enter(stranger)
	s.want(ErrNetworkChanged, err)
	s.want(ErrSignedOut, s.still(token, stranger))

	second := first
	second.Realm = "new"
	s.choose(second)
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
	s.choose(choice)
	p := Peer{Provider: "headscale", Realm: "old", Subject: "1", Kind: User, Name: "Maria"}
	_, err := s.enter(p)
	s.want(ErrWaitForAdmin, err)
	a, err := s.accept(p, "")
	s.ok(err)
	refused := Peer{Provider: "headscale", Realm: "old", Subject: "2", Kind: User}
	_, err = s.enter(refused)
	s.want(ErrWaitForAdmin, err)
	s.ok(s.refuse(refused))
	token, _ := s.inside(p)

	choice.Realm = "newer"
	s.want(ErrNetworkChanged, s.SetNetworkProvider(t.Context(), choice, "older"))
	s.ok(s.SetNetworkProvider(t.Context(), choice, "old"))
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
		got, err := s.accept(p, "")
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

	s.ok(s.refuse(maria()))
	for _, people := range []NewPeople{Ask, LetIn, Refuse} {
		s.choose(NetworkProvider{Provider: "tailscale", Enabled: true, NewPeople: people, Realm: tailnet})
		_, err = s.enter(maria())
		s.want(ErrNotInvited, err)
		_, err = s.WhoIsPeer(t.Context(), maria())
		s.want(ErrNotInvited, err)
	}
	a, err := s.accept(maria(), "")
	s.ok(err)
	if _, got := s.inside(maria()); got.ID != a.ID {
		t.Errorf("got %+v, want %+v", got, a)
	}
	if list, err := s.Visitors(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("got %+v and %v", list, err)
	}
	_, err = s.accept(maria(), "")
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
		_, err = s.accept(maria(), account)
		s.want(ErrOwnerMustLink, err)
	}
	_, err = s.accept(maria(), "nobody")
	s.want(ErrNotFound, err)

	// A second device goes to an account without a password.
	a, err := s.accept(maria(), "")
	s.ok(err)
	tablet := Peer{Provider: "tailscale", Realm: tailnet, Subject: "tablet", Kind: Device}
	_, err = s.enter(tablet)
	s.want(ErrWaitForAdmin, err)
	_, err = s.accept(tablet, a.ID)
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
	s.ok(s.ChangePassword(t.Context(), ion, home, ionPassword, otherPassword))
	s.want(ErrLinkedElsewhere, s.LinkPeer(t.Context(), ion, maria(), home, otherPassword))

	list, err := s.NetworkIdentities(t.Context(), a.ID)
	s.ok(err)
	if len(list) != 1 || list[0].Name != "Maria" {
		t.Fatalf("got %+v", list)
	}
	s.want(ErrNotFound, s.UnlinkIdentity(t.Context(), ion.Account.ID, "tailscale", list[0].ID, false))
	s.want(ErrNotFound, s.UnlinkIdentity(t.Context(), a.ID, "password", a.ID, false))
	s.ok(s.UnlinkIdentity(t.Context(), a.ID, "tailscale", list[0].ID, false))
	s.want(ErrSignedOut, s.still(token, maria()))
	s.ok(s.signIn("Ana", anaPassword))
}

func TestTheLastWayInStays(t *testing.T) {
	s := open(t, LetIn)
	token, a := s.inside(maria())
	s.want(ErrLastWayIn, s.UnlinkIdentity(t.Context(), a.ID, "tailscale", maria().id(), false))
	s.ok(s.still(token, maria()))
	s.ok(s.SetFirstPassword(t.Context(), a.ID, home, otherPassword))
	s.ok(s.UnlinkIdentity(t.Context(), a.ID, "tailscale", maria().id(), false))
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

func TestAResetDuringAPasswordChange(t *testing.T) {
	s := open(t, Refuse)
	_, ana := s.session("Ana", anaPassword)
	s.ok(s.LinkPeer(t.Context(), ana, maria(), home, anaPassword))
	s.inside(maria())
	s.reset()
	// What ChangePassword does last, when the reset was faster.
	s.ok(s.syncAdminsLocked(t.Context(), ana))
	s.ok(s.syncAdmins(t.Context()))
	_, err := s.enter(maria())
	s.want(ErrNotInvited, err)
	if list, err := s.NetworkIdentities(t.Context(), ana.Account.ID); err != nil || len(list) != 0 {
		t.Errorf("got %+v and %v, want no link", list, err)
	}
}

func TestAnAdminWithoutAPasswordStaysOut(t *testing.T) {
	s := open(t, LetIn)
	_, ana := s.session("Ana", anaPassword)
	s.ok(s.LinkPeer(t.Context(), ana, maria(), home, anaPassword))
	token, _ := s.inside(maria())
	s.ok(s.write(t.Context(), func(q *store.Queries) error { return q.DeletePasswordHash(t.Context(), ana.Account.ID) }))
	s.want(ErrSignedOut, s.still(token, maria()))
	_, err := s.enter(maria())
	s.want(ErrNotInvited, err)
	_, err = s.WhoIsPeer(t.Context(), maria())
	s.want(ErrNotInvited, err)
}

func TestADeviceIsNoPersonWithTheSameID(t *testing.T) {
	s := open(t, LetIn)
	token, a := s.inside(maria())
	device := maria()
	device.Kind, device.Name = Device, "TV"
	s.want(ErrSignedOut, s.still(token, device))
	_, err := s.enter(device)
	s.want(ErrWaitForAdmin, err)
	got, err := s.accept(device, "")
	s.ok(err)
	if got.ID == a.ID {
		t.Error("the TV has the account of Maria")
	}
	if _, still := s.inside(maria()); still.ID != a.ID {
		t.Error("Maria lost her account to the TV")
	}
}

func TestAnAdminDecidesOnlyAboutWhatTheySaw(t *testing.T) {
	s := open(t, Ask)
	her := maria()
	her.MustMatch = "maria"
	_, err := s.enter(her)
	s.want(ErrWaitForAdmin, err)
	seen := s.revision(her)
	thief := her
	thief.MustMatch = "thief" // but still calls itself Maria
	_, err = s.enter(thief)
	s.want(ErrWaitForAdmin, err)
	_, err = s.AcceptVisitor(t.Context(), "tailscale", her.id(), seen, "")
	s.want(ErrVisitorChanged, err)
	s.want(ErrVisitorChanged, s.RefuseVisitor(t.Context(), "tailscale", her.id(), seen))
	list, err := s.Visitors(t.Context())
	s.ok(err)
	if len(list) != 1 || list[0].MustMatch != "thief" || list[0].LinkedTo != "" {
		t.Fatalf("got %+v", list)
	}

	// The list also says whose ID it was.
	a, err := s.accept(thief, "")
	s.ok(err)
	_, err = s.enter(her)
	s.want(ErrWaitForAdmin, err)
	if list, err = s.Visitors(t.Context()); err != nil || len(list) != 1 || list[0].LinkedTo != a.ID {
		t.Errorf("got %+v and %v, want a link to %s", list, err, a.ID)
	}
}

func TestRefusedCountsMoreThanALink(t *testing.T) {
	s := open(t, LetIn)
	p := maria()
	p.MustMatch = "maria"
	token, _ := s.inside(p)
	changed := p
	changed.MustMatch = "maria2"
	_, err := s.enter(changed)
	s.want(ErrWaitForAdmin, err)
	s.ok(s.still(token, p)) // only waits
	s.ok(s.refuse(changed))
	s.want(ErrSignedOut, s.still(token, p))
	for _, again := range []Peer{p, changed} {
		_, err = s.enter(again)
		s.want(ErrNotInvited, err)
		_, err = s.WhoIsPeer(t.Context(), again)
		s.want(ErrNotInvited, err)
	}
	s.ok(s.ForgetVisitor(t.Context(), "tailscale", p.id()))
	s.inside(p)
	s.want(ErrSignedOut, s.still(token, p))
}

func TestOneNetworkWithTwoLinks(t *testing.T) {
	s := claimed(t)
	choice := NetworkProvider{Provider: "headscale", Enabled: true, NewPeople: LetIn, Realm: "a"}
	s.choose(choice)
	atA := Peer{Provider: "headscale", Realm: "a", Subject: "1", Kind: User, Name: "Maria"}
	refusedAtA := Peer{Provider: "headscale", Realm: "a", Subject: "2", Kind: User}
	_, a := s.inside(atA)
	_, gone := s.inside(refusedAtA)
	s.ok(s.DeleteMember(t.Context(), gone.ID))

	// First the admin says that it is another network, and then notices.
	choice.Realm = "b"
	s.choose(choice)
	atB, refusedAtB := atA, refusedAtA
	atB.Realm, refusedAtB.Realm = "b", "b"
	_, b := s.inside(atB)
	s.inside(refusedAtB)
	choice.Realm = "a"
	s.choose(choice)
	choice.Realm = "b"
	s.want(ErrLinkedTwice, s.SetNetworkProvider(t.Context(), choice, "a"))
	if _, still := s.inside(atA); still.ID != a.ID {
		t.Error("the failed change did something")
	}

	s.ok(s.DeleteMember(t.Context(), b.ID))
	s.ok(s.ForgetVisitor(t.Context(), "headscale", atB.id()))
	s.ok(s.unlinkAll(refusedAtB))
	s.ok(s.SetNetworkProvider(t.Context(), choice, "a"))
	if _, got := s.inside(atB); got.ID != a.ID {
		t.Error("Maria didn't get her first account back")
	}
	_, err := s.enter(refusedAtB)
	s.want(ErrNotInvited, err)
}

// unlinkAll takes away every link of an account, also the last way in.
func (s *server) unlinkAll(p Peer) error {
	a, err := s.WhoIsPeerAnywhere(p)
	if err != nil {
		return err
	}
	return s.write(s.t.Context(), func(q *store.Queries) error { return q.UnlinkAll(s.t.Context(), a) })
}

func (s *server) WhoIsPeerAnywhere(p Peer) (string, error) {
	row, err := s.read.GetNetworkIdentity(s.t.Context(), store.GetNetworkIdentityParams{Provider: p.Provider, Subject: p.id()})
	return row.Account.ID, err
}

func TestALinkThatDoesntWorkIsNoWayIn(t *testing.T) {
	s := claimed(t)
	choice := NetworkProvider{Provider: "headscale", Enabled: true, NewPeople: Ask, Realm: "a"}
	s.choose(choice)
	atA := Peer{Provider: "headscale", Realm: "a", Subject: "1", Kind: User, Name: "Maria"}
	_, err := s.enter(atA)
	s.want(ErrWaitForAdmin, err)
	a, err := s.accept(atA, "")
	s.ok(err)
	choice.Realm = "b"
	s.choose(choice)
	atB := atA
	atB.Realm = "b"
	_, err = s.AddPeer(t.Context(), atB, a.ID)
	s.ok(err)
	s.want(ErrLastWayIn, s.UnlinkIdentity(t.Context(), a.ID, "headscale", atB.id(), false))

	// A first password that is too old doesn't help either.
	s.ok(s.SetFirstPassword(t.Context(), a.ID, home, otherPassword))
	s.pass(firstPasswordLifetime + time.Hour)
	s.want(ErrLastWayIn, s.UnlinkIdentity(t.Context(), a.ID, "headscale", atB.id(), false))
	s.ok(s.UnlinkIdentity(t.Context(), a.ID, "headscale", atA.id(), false))
}

func TestARefusedLinkIsNoWayIn(t *testing.T) {
	s := open(t, Ask)
	her, tablet := maria(), maria()
	her.MustMatch, tablet.Subject, tablet.Kind = "maria", "tablet", Device
	a, err := s.AddPeer(t.Context(), her, "")
	s.ok(err)
	_, err = s.AddPeer(t.Context(), tablet, a.ID)
	s.ok(err)
	her.MustMatch = "maria2"
	_, err = s.enter(her)
	s.want(ErrWaitForAdmin, err)
	s.ok(s.refuse(her))
	s.want(ErrLastWayIn, s.UnlinkIdentity(t.Context(), a.ID, "tailscale", tablet.id(), false))
	s.inside(tablet)
}

func TestAnAdminTakesAnIdentityAway(t *testing.T) {
	s := open(t, LetIn)
	token, a := s.inside(maria())
	s.ok(s.SetFirstPassword(t.Context(), a.ID, home, otherPassword))
	s.ok(s.UnlinkIdentity(t.Context(), a.ID, "tailscale", maria().id(), true))
	s.want(ErrSignedOut, s.still(token, maria()))
	_, err := s.enter(maria())
	s.want(ErrNotInvited, err) // although new people come in
}

func TestAPersonHasALimitOfSessions(t *testing.T) {
	s := open(t, LetIn)
	first, a := s.inside(maria())
	var last string
	for range maxPeerSessions {
		s.pass(time.Second)
		last, _ = s.inside(maria())
	}
	list, err := s.Sessions(t.Context(), a)
	s.ok(err)
	if len(list) != maxPeerSessions {
		t.Errorf("got %d sessions, want %d", len(list), maxPeerSessions)
	}
	s.want(ErrSignedOut, s.still(first, maria()))
	s.ok(s.still(last, maria()))
}

func TestAFirstPasswordDoesntDisturbTheProvider(t *testing.T) {
	s := open(t, LetIn)
	_, a := s.inside(maria())
	s.ok(s.SetFirstPassword(t.Context(), a.ID, home, otherPassword))
	if _, now := s.inside(maria()); now.MustChangePassword {
		t.Error("she has to change a password that she doesn't use")
	}
	_, session := s.session("Maria", otherPassword)
	if !session.Account.MustChangePassword {
		t.Error("the first password goes on working")
	}
	s.pass(firstPasswordLifetime + time.Hour)
	s.inside(maria())
}

func TestAFirstPasswordLinksNobody(t *testing.T) {
	s := open(t, Refuse)
	_, err := s.CreateMember(t.Context(), "Ion", home, ionPassword)
	s.ok(err)
	_, ion := s.session("Ion", ionPassword)
	s.want(ErrFirstPassword, s.LinkPeer(t.Context(), ion, maria(), home, ionPassword))
	s.ok(s.ChangePassword(t.Context(), ion, home, ionPassword, otherPassword))
	s.ok(s.LinkPeer(t.Context(), ion, maria(), home, otherPassword))
}

func TestAnAdminAddsPeopleWhileNobodyMayAsk(t *testing.T) {
	s := open(t, Refuse)
	p := maria()
	p.MustMatch = "maria"
	a, err := s.AddPeer(t.Context(), p, "")
	s.ok(err)
	if _, got := s.inside(p); got.ID != a.ID || got.Role != Member {
		t.Errorf("got %+v, want %+v", got, a)
	}
	_, err = s.AddPeer(t.Context(), p, "")
	s.want(ErrLinkedElsewhere, err)
	other := p
	other.Realm = "elsewhere"
	_, err = s.AddPeer(t.Context(), other, "")
	s.want(ErrNetworkChanged, err)
	_, ana := s.session("Ana", anaPassword)
	other = p
	other.Subject = "1002"
	_, err = s.AddPeer(t.Context(), other, ana.Account.ID)
	s.want(ErrOwnerMustLink, err)

	// Somebody who had an account reaches the admin, although new people don't.
	p.MustMatch = "maria2"
	_, err = s.WhoIsPeer(t.Context(), p)
	s.want(ErrIdentityChanged, err)
	_, err = s.enter(p)
	s.want(ErrWaitForAdmin, err)
	_, err = s.accept(p, a.ID)
	s.ok(err)
	if _, got := s.inside(p); got.ID != a.ID {
		t.Error("she lost her account")
	}
}

func TestAnOlderDatabaseKeepsItsSessions(t *testing.T) {
	older := fstest.MapFS{}
	for _, name := range []string{"0001_accounts.sql", "0002_jobs.sql"} {
		text, err := fs.ReadFile(db.Migrations(), name)
		if err != nil {
			t.Fatal(err)
		}
		older[name] = &fstest.MapFile{Data: text}
	}
	path := filepath.Join(t.TempDir(), "acasa.db")
	d, err := database.Open(t.Context(), path, older)
	if err != nil {
		t.Fatal(err)
	}
	const token = TokenPrefix + "from-before"
	hash, err := password.Hash(ionPassword)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	err = d.Write(t.Context(), func(tx *sql.Tx) error {
		_, a := tx.ExecContext(t.Context(), "INSERT INTO accounts (id, name, name_key, role, must_change_password, created_at) VALUES ('ion', 'Ion', 'ion', 'member', 0, ?)", now)
		_, b := tx.ExecContext(t.Context(), "INSERT INTO identities (provider, subject, account_id, secret, created_at) VALUES ('password', 'ion', 'ion', ?, ?)", hash, now)
		_, c := tx.ExecContext(t.Context(), "INSERT INTO sessions (id, token_hash, account_id, client, created_at, last_used_at) VALUES ('s', ?, 'ion', 'phone', ?, ?)", hashToken(token), now, now)
		return errors.Join(a, b, c)
	})
	if err = errors.Join(err, d.Close()); err != nil {
		t.Fatal(err)
	}

	if d, err = database.Open(t.Context(), path, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	s := New(d, nil)
	if session, err := s.Authenticate(t.Context(), token); err != nil || session.Account.ID != "ion" || session.Provider != "" {
		t.Errorf("got %+v and %v", session, err)
	}
	if _, err := s.SignIn(t.Context(), "Ion", home, ionPassword, phone); err != nil {
		t.Errorf("the old password doesn't work: %v", err)
	}
}
