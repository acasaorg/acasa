package accounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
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

// Peer is somebody whom a provider knows. For a request, only the gateway may
// make one, after it has checked that the request came through that provider and
// isn't from the internet. For AddPeer, it comes from the provider's own list.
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
	maxWaiting      = 20
	maxPeerText     = 512
	maxPeerSessions = 20 // of one person or device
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
	ErrVisitorChanged  = &Error{Code: "visitor_changed"}
	ErrLinkedTwice     = &Error{Code: "linked_in_both_networks"}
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
	// MustMatch is for example a login name. It is what an admin should look at.
	MustMatch string
	// LinkedTo is the account that this ID belonged to under another MustMatch.
	// Accepting the visitor takes it away from there.
	LinkedTo string
	// Revision changes with everything above, so that an admin decides only
	// about what they have seen.
	Revision string
	Refused  bool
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
		(p.Kind != User && p.Kind != Device) || len(p.MustMatch) > maxPeerText || !utf8.ValidString(p.MustMatch) ||
		// An admin compares this with their own eyes.
		strings.ContainsFunc(p.MustMatch, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return Peer{}, ErrNoIdentity
	}
	// Somebody else can get an address or a name later.
	if strings.Contains(p.Subject, "@") || strings.EqualFold(p.Subject, strings.TrimSpace(p.Email)) ||
		strings.EqualFold(p.Subject, strings.TrimSpace(p.Name)) {
		return Peer{}, ErrNoIdentity
	}
	p.Name, p.Email = toShow(p.Name), toShow(p.Email)
	return p, nil
}

// id names the peer in the database. None of the parts has a space, so two peers
// can never get the same one.
func (p Peer) id() string { return p.Realm + " " + string(p.Kind) + " " + p.Subject }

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
// With sameAs, the admin says that the new realm is the network that had this
// realm before, and all links go on. If somebody is linked in both already, it
// changes nothing and returns ErrLinkedTwice. Without sameAs, the old links
// stay, but sign nobody in.
func (s *Service) SetNetworkProvider(ctx context.Context, want NetworkProvider, sameAs string) error {
	if !goodProvider(want.Provider) || !goodID(want.Realm) ||
		(want.NewPeople != Refuse && want.NewPeople != Ask && want.NewPeople != LetIn) {
		return ErrBadChoice
	}
	return s.writeAndEnd(ctx, func(q *store.Queries) error {
		before, err := q.GetNetworkProvider(ctx, want.Provider)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if sameAs != "" && sameAs != before.Realm {
			return ErrNetworkChanged // the admin saw an older page
		}
		moved := err == nil && before.Realm != want.Realm
		if moved && sameAs != "" {
			if err := moveRealm(ctx, q, want.Provider, before.Realm, want.Realm); err != nil {
				return err
			}
		}
		if moved || !want.Enabled {
			if err := q.DeleteProviderSessions(ctx, want.Provider); err != nil {
				return err
			}
			// Their places are for people who can come in. They may ask again.
			if err := q.DeleteWaiting(ctx, want.Provider); err != nil {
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

func moveRealm(ctx context.Context, q *store.Queries, provider, from, to string) error {
	n, err := q.CountCollidingIdentities(ctx, store.CountCollidingIdentitiesParams{NewRealm: to, OldRealm: from, Provider: provider})
	if err != nil {
		return err
	}
	if n > 0 {
		return ErrLinkedTwice
	}
	if err := q.MoveIdentities(ctx, store.MoveIdentitiesParams{NewRealm: to, OldRealm: from, Provider: provider}); err != nil {
		return err
	}
	if err := q.MoveRefused(ctx, store.MoveRefusedParams{NewRealm: to, OldRealm: from, Provider: provider}); err != nil {
		return err
	}
	return q.DeleteVisitorsOf(ctx, store.DeleteVisitorsOfParams{Provider: provider, Realm: from})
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

// linked returns the account that a peer can sign in to. ErrNotFound means that
// there is none, ErrIdentityChanged that the ID may belong to somebody else now,
// and ErrNotInvited that an admin refused them, which counts more than a link.
func linked(ctx context.Context, q *store.Queries, p Peer) (store.Account, error) {
	v, err := q.GetVisitor(ctx, store.GetVisitorParams{Provider: p.Provider, Subject: p.id()})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return store.Account{}, err
	}
	if v.Refused != 0 {
		return store.Account{}, ErrNotInvited
	}
	row, err := q.GetNetworkIdentity(ctx, store.GetNetworkIdentityParams{Provider: p.Provider, Subject: p.id()})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return store.Account{}, ErrNotFound
	case err != nil:
		return store.Account{}, err
	case row.Identity.MustMatch != p.MustMatch: // also when it is empty now
		return store.Account{}, ErrIdentityChanged
	}
	if Role(row.Account.Role) == Admin {
		// Without a password, this admin was reset.
		if _, err := q.GetPassword(ctx, row.Account.ID); errors.Is(err, sql.ErrNoRows) {
			return store.Account{}, ErrNotInvited
		} else if err != nil {
			return store.Account{}, err
		}
	}
	return row.Account, nil
}

// WhoIsPeer says whose account a peer can sign in to, for "Continue as Maria".
// It changes nothing. Without an account, it returns what the person should see:
//   - ErrNotFound if SignInPeer lets them in or asks an admin
//   - ErrIdentityChanged if SignInPeer asks an admin, because the ID was linked
//   - ErrWaitForAdmin or ErrNotInvited, as SignInPeer does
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
	changed := errors.Is(err, ErrIdentityChanged)
	if !changed && !errors.Is(err, ErrNotFound) {
		return Account{}, err
	}
	switch decide(p, NewPeople(choice.NewPeople), changed) {
	case Refuse:
		return Account{}, ErrNotInvited
	case LetIn:
		return Account{}, ErrNotFound
	}
	_, waits := s.read.GetVisitor(ctx, store.GetVisitorParams{Provider: p.Provider, Subject: p.id()})
	switch {
	case waits == nil:
		return Account{}, ErrWaitForAdmin
	case errors.Is(waits, sql.ErrNoRows):
		return Account{}, err
	}
	return Account{}, waits
}

// decide says what happens to somebody who has no account to sign in to.
func decide(p Peer, choice NewPeople, changed bool) NewPeople {
	if changed || (choice == LetIn && p.Kind == Device) {
		return Ask // a machine is no person, and a changed ID may be somebody else
	}
	return choice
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

// welcome is for somebody who can't sign in yet, and wasn't refused.
func (s *Service) welcome(ctx context.Context, q *store.Queries, p Peer, choice NewPeople, changed bool) (store.Account, error) {
	switch decide(p, choice, changed) {
	case Refuse:
		return store.Account{}, ErrNotInvited
	case LetIn:
		if err := forget(ctx, q, p.Provider, p.id()); err != nil && !errors.Is(err, ErrNotFound) {
			return store.Account{}, err
		}
		return s.createFor(ctx, q, p.visitor())
	}
	_, err := q.GetVisitor(ctx, store.GetVisitorParams{Provider: p.Provider, Subject: p.id()})
	known := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return store.Account{}, err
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
		list[i] = visitorFrom(r.NetworkVisitor, r.LinkedTo)
	}
	return list, nil
}

func visitorFrom(r store.NetworkVisitor, linkedTo string) Visitor {
	v := Visitor{
		NetworkIdentity: NetworkIdentity{
			Provider: r.Provider, Kind: PeerKind(r.Kind), ID: r.Subject, Name: r.ShownName, Email: r.ShownEmail, CreatedAt: time.UnixMilli(r.CreatedAt),
		},
		MustMatch: r.MustMatch, LinkedTo: linkedTo, Refused: r.Refused != 0,
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%q", []string{r.Provider, r.Subject, r.MustMatch, r.ShownName, r.ShownEmail, linkedTo, strconv.FormatInt(r.Refused, 10)}))
	v.Revision = hex.EncodeToString(sum[:16])
	return v
}

// seen returns a visitor if they are still as in the list that an admin saw.
func seen(ctx context.Context, q *store.Queries, provider, id, revision string) (store.NetworkVisitor, error) {
	row, err := q.GetVisitorAndLink(ctx, store.GetVisitorAndLinkParams{Provider: provider, Subject: id})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return store.NetworkVisitor{}, ErrNotFound
	case err != nil:
		return store.NetworkVisitor{}, err
	case visitorFrom(row.NetworkVisitor, row.LinkedTo).Revision != revision:
		return store.NetworkVisitor{}, ErrVisitorChanged
	}
	return row.NetworkVisitor, nil
}

// AcceptVisitor lets a visitor in, also one who was refused before. An empty
// account makes a new member. An account with a password can't be chosen: its
// owner links it with LinkPeer.
func (s *Service) AcceptVisitor(ctx context.Context, provider, id, revision, account string) (Account, error) {
	var a store.Account
	err := s.write(ctx, func(q *store.Queries) error {
		v, err := seen(ctx, q, provider, id, revision)
		if err != nil {
			return err
		}
		a, err = s.accept(ctx, q, v, account)
		return err
	})
	return fromStore(a), err
}

// AddPeer lets an admin link somebody from the provider's own list, before they
// have ever come. The account is as in AcceptVisitor.
func (s *Service) AddPeer(ctx context.Context, p Peer, account string) (Account, error) {
	p, err := p.check()
	if err != nil {
		return Account{}, err
	}
	var a store.Account
	err = s.write(ctx, func(q *store.Queries) error {
		if _, err := allowed(ctx, q, p); err != nil {
			return err
		}
		_, err := q.GetNetworkIdentity(ctx, store.GetNetworkIdentityParams{Provider: p.Provider, Subject: p.id()})
		if err == nil {
			return ErrLinkedElsewhere
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		a, err = s.accept(ctx, q, p.visitor(), account)
		return err
	})
	return fromStore(a), err
}

func (s *Service) accept(ctx context.Context, q *store.Queries, v store.NetworkVisitor, account string) (store.Account, error) {
	if err := forget(ctx, q, v.Provider, v.Subject); err != nil && !errors.Is(err, ErrNotFound) {
		return store.Account{}, err
	}
	if account == "" {
		return s.createFor(ctx, q, v)
	}
	if err := wantNoPassword(ctx, q, account); err != nil {
		return store.Account{}, err
	}
	a, err := q.GetAccount(ctx, account)
	if err != nil {
		return a, err
	}
	return a, s.link(ctx, q, account, v)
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
func (s *Service) RefuseVisitor(ctx context.Context, provider, id, revision string) error {
	return s.writeAndEnd(ctx, func(q *store.Queries) error {
		v, err := seen(ctx, q, provider, id, revision)
		if err != nil {
			return err
		}
		return s.refuse(ctx, q, v)
	})
}

func (s *Service) refuse(ctx context.Context, q *store.Queries, v store.NetworkVisitor) error {
	v.Refused = 1
	if err := q.SaveVisitor(ctx, store.SaveVisitorParams(v)); err != nil {
		return err
	}
	return q.DeleteIdentitySessions(ctx, store.DeleteIdentitySessionsParams{Provider: v.Provider, Subject: v.Subject})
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
		a, err := q.GetAccount(ctx, account)
		if err != nil {
			return err
		}
		if a.MustChangePassword != 0 { // somebody else knows this password too
			return ErrFirstPassword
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

// UnlinkIdentity takes an identity away from its account and ends its sessions,
// but never the last way in. With keepOut, which is for admins, the person is
// refused from then on. Otherwise they are new again.
func (s *Service) UnlinkIdentity(ctx context.Context, account, provider, id string, keepOut bool) error {
	return s.writeAndEnd(ctx, func(q *store.Queries) error {
		row, err := q.GetNetworkIdentity(ctx, store.GetNetworkIdentityParams{Provider: provider, Subject: id})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		n, err := q.UnlinkIdentity(ctx, store.UnlinkIdentityParams{Provider: provider, Subject: id, AccountID: account})
		if err := wantOne(n, err); err != nil {
			return err
		}
		if err := s.wantWayIn(ctx, q, row.Account); err != nil {
			return err // and nothing is saved
		}
		if keepOut {
			return s.refuse(ctx, q, s.visitorOf(row.Identity))
		}
		return q.DeleteIdentitySessions(ctx, store.DeleteIdentitySessionsParams{Provider: provider, Subject: id})
	})
}

// wantWayIn returns ErrLastWayIn if nobody can sign in to an account now: a
// provider that is off or has another network doesn't count, and neither does a
// refused link or a first password that is too old.
func (s *Service) wantWayIn(ctx context.Context, q *store.Queries, a store.Account) error {
	p, err := q.GetPassword(ctx, a.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && !s.firstPasswordExpired(a, p.CreatedAt) {
		return nil
	}
	n, err := q.CountUsableIdentities(ctx, a.ID)
	if err == nil && n == 0 {
		return ErrLastWayIn
	}
	return err
}

func (s *Service) visitorOf(r store.Identity) store.NetworkVisitor {
	return store.NetworkVisitor{
		Provider: r.Provider, Subject: r.Subject, Kind: r.Kind, MustMatch: r.MustMatch,
		ShownName: r.ShownName, ShownEmail: r.ShownEmail, CreatedAt: s.now().UnixMilli(),
	}
}

// refuseIdentities keeps the people behind an account out after it is deleted.
func (s *Service) refuseIdentities(ctx context.Context, q *store.Queries, account string) error {
	rows, err := q.ListNetworkIdentities(ctx, account)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err := s.refuse(ctx, q, s.visitorOf(r)); err != nil {
			return err
		}
	}
	return nil
}
