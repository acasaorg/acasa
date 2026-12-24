package accounts

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/acasaorg/acasa/internal/accounts/store"
)

// This file is about signing in through a remote access provider.
// docs/architecture/network-identity.md explains the rules.

// PeerKind is what a provider knows about a caller.
type PeerKind string

// Only these two can sign in. A name that can change never can.
const (
	User   PeerKind = "user"   // a person, by a permanent ID
	Device PeerKind = "device" // a device, by a permanent ID
)

// Peer is who a provider says is calling. Only the gateway may make one, after
// it has checked that the request came through that provider and isn't from the
// internet.
type Peer struct {
	Provider string
	Realm    string // the network in which Subject is valid
	Subject  string
	Kind     PeerKind
	// MustMatch has to stay the same after linking, for example a login name.
	MustMatch string
	// Name and Email are only shown. They never match anybody.
	Name, Email string
}

// NewPeople is what happens to somebody without an account.
type NewPeople string

// The choices of an admin.
const (
	Refuse NewPeople = "refuse"
	Ask    NewPeople = "ask"
	LetIn  NewPeople = "let_in"
)

const (
	maxWaiting  = 20
	maxPeerText = 512
)

// Problems with signing in through a provider.
var (
	ErrNetworkOff      = &Error{Code: "network_sign_in_off"}
	ErrNetworkChanged  = &Error{Code: "network_changed"}
	ErrNoIdentity      = &Error{Code: "no_network_identity"}
	ErrIdentityChanged = &Error{Code: "network_identity_changed"}
	ErrNotInvited      = &Error{Code: "not_invited"}
	ErrWaitForAdmin    = &Error{Code: "wait_for_admin"}
	ErrTooManyWaiting  = &Error{Code: "too_many_waiting"}
	ErrOwnerMustLink   = &Error{Code: "owner_must_link"}
	ErrLinkedElsewhere = &Error{Code: "linked_to_another_account"}
	ErrLastWayIn       = &Error{Code: "last_way_in"}
	ErrBadChoice       = &Error{Code: "bad_choice"}
)

// NetworkProvider is what an admin chose for a provider.
type NetworkProvider struct {
	Provider  string
	Enabled   bool
	NewPeople NewPeople
	Realm     string // the network that the admin confirmed
}

// NetworkIdentity is a person or a device that can sign in to an account.
type NetworkIdentity struct {
	Provider  string
	Kind      PeerKind
	ID        string // names it in later calls. Not a secret
	Name      string
	Email     string
	CreatedAt time.Time
}

// Visitor has no account, and waits for an admin or was refused.
type Visitor struct {
	NetworkIdentity
	Refused bool
}

var providerName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)

// These are other rows in the same table.
func goodProvider(name string) bool {
	return providerName.MatchString(name) && name != passwordProvider && name != "passkey" && name != "oidc"
}

const passwordProvider = "password"

func goodID(text string) bool {
	return text != "" && len(text) <= maxPeerText && utf8.ValidString(text) &&
		!strings.ContainsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) })
}

// check returns the peer with texts that are safe to show, or ErrNoIdentity.
func (p Peer) check() (Peer, error) {
	if !goodProvider(p.Provider) || !goodID(p.Realm) || !goodID(p.Subject) || p.Subject == "0" ||
		(p.Kind != User && p.Kind != Device) || len(p.MustMatch) > maxPeerText || !utf8.ValidString(p.MustMatch) {
		return Peer{}, ErrNoIdentity
	}
	p.Name, p.Email = toShow(p.Name), toShow(p.Email)
	return p, nil
}

// id names the peer in the database. A realm has no space, so two peers can
// never get the same one.
func (p Peer) id() string { return p.Realm + " " + p.Subject }

// visitor is what the database keeps about a peer.
func (p Peer) visitor() store.NetworkVisitor {
	return store.NetworkVisitor{
		Provider: p.Provider, Subject: p.id(), Kind: string(p.Kind), MustMatch: p.MustMatch, ShownName: p.Name, ShownEmail: p.Email,
	}
}

func toShow(text string) string {
	text = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, ""))
	return firstRunes(strings.TrimSpace(text), 100)
}

func firstRunes(text string, n int) string {
	for i := range text {
		if n == 0 {
			return text[:i]
		}
		n--
	}
	return text
}

// NetworkProviders lists what was chosen so far. A provider that isn't in the
// list is off.
func (s *Service) NetworkProviders(ctx context.Context) ([]NetworkProvider, error) {
	rows, err := s.read.ListNetworkProviders(ctx)
	if err != nil {
		return nil, err
	}
	list := make([]NetworkProvider, len(rows))
	for i, r := range rows {
		list[i] = NetworkProvider{Provider: r.Provider, Enabled: r.Enabled != 0, NewPeople: NewPeople(r.NewPeople), Realm: r.Realm}
	}
	return list, nil
}

// SetNetworkProvider saves the choice of an admin. Turning it off, or another
// realm, ends all sessions that began through this provider.
//
// With sameNetwork, the admin says that the new realm is the old network, and
// all links go on. Otherwise the old ones stay, but sign nobody in.
func (s *Service) SetNetworkProvider(ctx context.Context, want NetworkProvider, sameNetwork bool) error {
	if !goodProvider(want.Provider) || !goodID(want.Realm) ||
		(want.NewPeople != Refuse && want.NewPeople != Ask && want.NewPeople != LetIn) {
		return ErrBadChoice
	}
	return s.write(ctx, func(q *store.Queries) error {
		before, err := q.GetNetworkProvider(ctx, want.Provider)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		moved := err == nil && before.Realm != want.Realm
		if moved && sameNetwork {
			err := q.MoveIdentities(ctx, store.MoveIdentitiesParams{NewRealm: want.Realm, OldRealm: before.Realm, Provider: want.Provider})
			if err != nil {
				return err
			}
			err = q.MoveVisitors(ctx, store.MoveVisitorsParams{NewRealm: want.Realm, OldRealm: before.Realm, Provider: want.Provider})
			if err != nil {
				return err
			}
		}
		if moved || !want.Enabled {
			if err := q.DeleteProviderSessions(ctx, want.Provider); err != nil {
				return err
			}
		}
		enabled := int64(0)
		if want.Enabled {
			enabled = 1
		}
		return q.SetNetworkProvider(ctx, store.SetNetworkProviderParams{
			Provider: want.Provider, Enabled: enabled, NewPeople: string(want.NewPeople), Realm: want.Realm,
		})
	})
}

// allowed returns the choice for the provider of a peer, if it is on and the
// peer is in the network that an admin confirmed.
func allowed(ctx context.Context, q *store.Queries, p Peer) (store.NetworkProvider, error) {
	choice, err := q.GetNetworkProvider(ctx, p.Provider)
	switch {
	case errors.Is(err, sql.ErrNoRows) || (err == nil && choice.Enabled == 0):
		return choice, ErrNetworkOff
	case err != nil:
		return choice, err
	case choice.Realm != p.Realm:
		return choice, ErrNetworkChanged
	}
	return choice, nil
}

// linked returns the account of a peer, or ErrNotFound.
func linked(ctx context.Context, q *store.Queries, p Peer) (store.Account, error) {
	row, err := q.GetNetworkIdentity(ctx, store.GetNetworkIdentityParams{Provider: p.Provider, Subject: p.id()})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return store.Account{}, ErrNotFound
	case err != nil:
		return store.Account{}, err
	case row.Identity.MustMatch != p.MustMatch: // also when it is empty now
		return store.Account{}, ErrIdentityChanged
	}
	return row.Account, nil
}

// WhoIsPeer says whose account a peer can sign in to, for "Continue as Maria".
// It changes nothing. Its errors are those of SignInPeer.
func (s *Service) WhoIsPeer(ctx context.Context, p Peer) (Account, error) {
	p, err := p.check()
	if err != nil {
		return Account{}, err
	}
	choice, err := allowed(ctx, s.read, p)
	if err != nil {
		return Account{}, err
	}
	a, err := linked(ctx, s.read, p)
	if err == nil {
		return fromStore(a), nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Account{}, err
	}
	v, err := s.read.GetVisitor(ctx, store.GetVisitorParams{Provider: p.Provider, Subject: p.id()})
	switch {
	case err == nil && v.Refused == 0:
		return Account{}, ErrWaitForAdmin
	case err == nil || (errors.Is(err, sql.ErrNoRows) && NewPeople(choice.NewPeople) == Refuse):
		return Account{}, ErrNotInvited
	case errors.Is(err, sql.ErrNoRows):
		return Account{}, ErrNotFound // may ask, or come in
	}
	return Account{}, err
}

// SignInPeer signs in whoever is behind a request from a provider, without a
// password. Somebody new is refused, waits for an admin, or gets an account, as
// an admin chose.
func (s *Service) SignInPeer(ctx context.Context, p Peer, client string) (token string, err error) {
	p, err = p.check()
	if err != nil {
		return "", err
	}
	// What the person has to be told, although something is saved.
	var tell error
	err = s.write(ctx, func(q *store.Queries) error {
		choice, err := allowed(ctx, q, p)
		if err != nil {
			return err
		}
		a, err := linked(ctx, q, p)
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrIdentityChanged) {
			a, err = s.welcome(ctx, q, p, NewPeople(choice.NewPeople), errors.Is(err, ErrIdentityChanged))
			if errors.Is(err, ErrWaitForAdmin) {
				tell = err
				return nil
			}
		}
		if err != nil {
			return err
		}
		token, err = s.createSession(ctx, q, a.ID, client, p.Provider, p.id())
		return err
	})
	if err == nil {
		err = tell
	}
	if err != nil {
		return "", err
	}
	return token, nil
}

// welcome decides about somebody who can't sign in yet. With changed, the ID is
// linked, but may belong to somebody else now, so an admin always decides.
func (s *Service) welcome(ctx context.Context, q *store.Queries, p Peer, choice NewPeople, changed bool) (store.Account, error) {
	v, err := q.GetVisitor(ctx, store.GetVisitorParams{Provider: p.Provider, Subject: p.id()})
	known := err == nil
	switch {
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return store.Account{}, err
	case known && v.Refused != 0:
		return store.Account{}, ErrNotInvited
	case changed && choice == Refuse:
		return store.Account{}, ErrIdentityChanged
	case choice == Refuse:
		return store.Account{}, ErrNotInvited
	case choice == LetIn && p.Kind == User && !changed:
		if err := forget(ctx, q, p.Provider, p.id()); err != nil && !errors.Is(err, ErrNotFound) {
			return store.Account{}, err
		}
		return s.createFor(ctx, q, p.visitor())
	}
	if !known {
		n, err := q.CountWaiting(ctx)
		if err != nil {
			return store.Account{}, err
		}
		if n >= maxWaiting {
			return store.Account{}, ErrTooManyWaiting
		}
	}
	waiting := p.visitor()
	waiting.CreatedAt = s.now().UnixMilli()
	if err := q.SaveVisitor(ctx, store.SaveVisitorParams(waiting)); err != nil {
		return store.Account{}, err
	}
	return store.Account{}, ErrWaitForAdmin
}

// createFor makes a member without a password.
func (s *Service) createFor(ctx context.Context, q *store.Queries, v store.NetworkVisitor) (store.Account, error) {
	a := store.Account{ID: rand.Text(), Role: string(Member), CreatedAt: s.now().UnixMilli()}
	var err error
	if a.Name, a.NameKey, err = freeName(ctx, q, v.ShownName, v.Provider); err != nil {
		return a, err
	}
	if err := q.CreateAccount(ctx, store.CreateAccountParams(a)); err != nil {
		return a, err
	}
	return a, s.link(ctx, q, a.ID, v)
}

// freeName never returns the name of an existing account, because a name from
// outside must not lead to it.
func freeName(ctx context.Context, q *store.Queries, wish, provider string) (shown, key string, err error) {
	wish = strings.TrimSpace(firstRunes(wish, maxName-6)) // room for a number
	if _, _, err := cleanName(wish); err != nil {
		wish = provider
	}
	for n := 1; n < 100_000; n++ {
		name := wish
		if n > 1 {
			name += " " + strconv.Itoa(n)
		}
		if shown, key, err = cleanName(name); err != nil {
			return "", "", err
		}
		if err = wantFreeName(ctx, q, key, ""); !errors.Is(err, ErrNameTaken) {
			return shown, key, err
		}
	}
	return "", "", ErrNameTaken
}

// link replaces an older link of the same identity and ends its sessions.
func (s *Service) link(ctx context.Context, q *store.Queries, account string, v store.NetworkVisitor) error {
	if err := q.DeleteIdentitySessions(ctx, store.DeleteIdentitySessionsParams{Provider: v.Provider, Subject: v.Subject}); err != nil {
		return err
	}
	return q.LinkIdentity(ctx, store.LinkIdentityParams{
		Provider: v.Provider, Subject: v.Subject, AccountID: account, Kind: v.Kind, MustMatch: v.MustMatch,
		ShownName: v.ShownName, ShownEmail: v.ShownEmail, CreatedAt: s.now().UnixMilli(),
	})
}

func forget(ctx context.Context, q *store.Queries, provider, id string) error {
	n, err := q.DeleteVisitor(ctx, store.DeleteVisitorParams{Provider: provider, Subject: id})
	return wantOne(n, err)
}

// Visitors lists who waits for an admin, then who was refused.
func (s *Service) Visitors(ctx context.Context) ([]Visitor, error) {
	rows, err := s.read.ListVisitors(ctx)
	if err != nil {
		return nil, err
	}
	list := make([]Visitor, len(rows))
	for i, r := range rows {
		list[i] = Visitor{
			NetworkIdentity: NetworkIdentity{
				Provider: r.Provider, Kind: PeerKind(r.Kind), ID: r.Subject, Name: r.ShownName, Email: r.ShownEmail, CreatedAt: time.UnixMilli(r.CreatedAt),
			},
			Refused: r.Refused != 0,
		}
	}
	return list, nil
}

// AcceptVisitor lets a visitor in, also one who was refused before. An empty
// account makes a new member. An account with a password can't be chosen: its
// owner links it with LinkPeer.
func (s *Service) AcceptVisitor(ctx context.Context, provider, id, account string) (Account, error) {
	var a store.Account
	err := s.write(ctx, func(q *store.Queries) error {
		v, err := q.GetVisitor(ctx, store.GetVisitorParams{Provider: provider, Subject: id})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if account == "" {
			a, err = s.createFor(ctx, q, v)
		} else {
			if err := wantNoPassword(ctx, q, account); err != nil {
				return err
			}
			if a, err = q.GetAccount(ctx, account); err == nil {
				err = s.link(ctx, q, account, v)
			}
		}
		if err != nil {
			return err
		}
		return forget(ctx, q, provider, id)
	})
	return fromStore(a), err
}

func wantNoPassword(ctx context.Context, q *store.Queries, account string) error {
	err := wantMember(ctx, q, account)
	if errors.Is(err, ErrIsAdmin) {
		return ErrOwnerMustLink
	}
	if err != nil {
		return err
	}
	_, err = q.GetPassword(ctx, account)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return ErrOwnerMustLink
}

// RefuseVisitor keeps a visitor out until ForgetVisitor or AcceptVisitor.
func (s *Service) RefuseVisitor(ctx context.Context, provider, id string) error {
	return s.write(ctx, func(q *store.Queries) error {
		v, err := q.GetVisitor(ctx, store.GetVisitorParams{Provider: provider, Subject: id})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		v.Refused = 1
		return q.SaveVisitor(ctx, store.SaveVisitorParams(v))
	})
}

// ForgetVisitor treats somebody as new again.
func (s *Service) ForgetVisitor(ctx context.Context, provider, id string) error {
	return s.write(ctx, func(q *store.Queries) error { return forget(ctx, q, provider, id) })
}

// LinkPeer lets a signed-in person use their account through a provider from
// now on. It needs their password, or a stolen session would be enough to stay.
func (s *Service) LinkPeer(ctx context.Context, who Session, p Peer, address, text string) error {
	p, err := p.check()
	if err != nil {
		return err
	}
	account, hash, err := s.checkPassword(ctx, who.Account.Name, address, text)
	if err != nil {
		return err
	}
	if account != who.Account.ID { // renamed in the meantime
		return ErrWrongPassword
	}
	return s.write(ctx, func(q *store.Queries) error {
		if _, err := allowed(ctx, q, p); err != nil {
			return err
		}
		if err := wantPassword(ctx, q, account, hash); err != nil {
			return err
		}
		v, err := q.GetVisitor(ctx, store.GetVisitorParams{Provider: p.Provider, Subject: p.id()})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if v.Refused != 0 {
			return ErrNotInvited
		}
		row, err := q.GetNetworkIdentity(ctx, store.GetNetworkIdentityParams{Provider: p.Provider, Subject: p.id()})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && row.Account.ID != account {
			return ErrLinkedElsewhere
		}
		if err := forget(ctx, q, p.Provider, p.id()); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		return s.link(ctx, q, account, p.visitor())
	})
}

// wantPassword makes sure that a password is still the one that was checked.
func wantPassword(ctx context.Context, q *store.Queries, account, hash string) error {
	p, err := q.GetPassword(ctx, account)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && p.Secret != hash) {
		return ErrWrongPassword
	}
	return err
}

// NetworkIdentities lists who can sign in to an account through a provider.
func (s *Service) NetworkIdentities(ctx context.Context, account string) ([]NetworkIdentity, error) {
	rows, err := s.read.ListNetworkIdentities(ctx, account)
	if err != nil {
		return nil, err
	}
	list := make([]NetworkIdentity, len(rows))
	for i, r := range rows {
		list[i] = NetworkIdentity{Provider: r.Provider, Kind: PeerKind(r.Kind), ID: r.Subject, Name: r.ShownName, Email: r.ShownEmail, CreatedAt: time.UnixMilli(r.CreatedAt)}
	}
	return list, nil
}

// UnlinkIdentity takes an identity away from its account and ends its sessions.
// Nobody can take away their own last way in.
func (s *Service) UnlinkIdentity(ctx context.Context, account, provider, id string) error {
	return s.write(ctx, func(q *store.Queries) error {
		n, err := q.UnlinkIdentity(ctx, store.UnlinkIdentityParams{Provider: provider, Subject: id, AccountID: account})
		if err := wantOne(n, err); err != nil {
			return err
		}
		if left, err := q.CountIdentities(ctx, account); err != nil || left == 0 {
			return errors.Join(err, ErrLastWayIn) // and nothing is saved
		}
		return q.DeleteIdentitySessions(ctx, store.DeleteIdentitySessionsParams{Provider: provider, Subject: id})
	})
}

// refuseIdentities keeps the people behind an account out after it is deleted.
func (s *Service) refuseIdentities(ctx context.Context, q *store.Queries, account string) error {
	rows, err := q.ListNetworkIdentities(ctx, account)
	if err != nil {
		return err
	}
	for _, r := range rows {
		err := q.SaveVisitor(ctx, store.SaveVisitorParams{
			Provider: r.Provider, Subject: r.Subject, Refused: 1, Kind: r.Kind, MustMatch: r.MustMatch,
			ShownName: r.ShownName, ShownEmail: r.ShownEmail, CreatedAt: s.now().UnixMilli(),
		})
		if err != nil {
			return err
		}
	}
	return nil
}
