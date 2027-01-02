// Package accounts knows who may use acasa and how they sign in.
// docs/architecture/accounts.md explains the rules.
package accounts

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/acasaorg/acasa/internal/accounts/store"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/password"
)

// Role is what an account may do.
type Role string

// The two roles.
const (
	Admin  Role = "admin"
	Member Role = "member"
)

const maxName = 64

// Account is a person who uses acasa.
type Account struct {
	ID        string
	Name      string
	Role      Role
	CreatedAt time.Time
	// MustChangePassword means that an admin chose the password. Until the
	// person has a new one, they can do nothing else.
	MustChangePassword bool
}

// Service is the only way to the accounts.
type Service struct {
	db    *database.DB
	read  *store.Queries
	host  hostdv1.HostServiceClient
	guard *guard
	now   func() time.Time

	ended func() // see OnEnd

	admins sync.Mutex // held while the admins change here and in acasa-hostd
}

// New returns a Service that keeps admins in step with acasa-hostd.
func New(db *database.DB, host hostdv1.HostServiceClient) *Service {
	s := &Service{db: db, read: store.New(db.Read()), host: host, now: time.Now, ended: func() {}}
	s.guard = newGuard(func() time.Time { return s.now() })
	return s
}

func (s *Service) write(ctx context.Context, fn func(*store.Queries) error) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error { return fn(store.New(tx)) })
}

// OnEnd is called after somebody may have lost a session or the way in, so that
// their open connections end at once. Call it before the first request.
func (s *Service) OnEnd(ended func()) { s.ended = ended }

// writeAndEnd is write for everything that can end sessions.
func (s *Service) writeAndEnd(ctx context.Context, fn func(*store.Queries) error) error {
	err := s.write(ctx, fn)
	if err == nil {
		s.ended()
	}
	return err
}

func fromStore(a store.Account) Account {
	return Account{
		ID: a.ID, Name: a.Name, Role: Role(a.Role), CreatedAt: time.UnixMilli(a.CreatedAt),
		MustChangePassword: a.MustChangePassword != 0,
	}
}

// cleanName returns the name to show and the one to compare.
func cleanName(name string) (shown, key string, err error) {
	shown = norm.NFC.String(strings.TrimSpace(name))
	if shown == "" || utf8.RuneCountInString(shown) > maxName || !utf8.ValidString(shown) {
		return "", "", ErrBadName
	}
	for _, r := range shown {
		if !unicode.IsPrint(r) { // also marks that nobody can see
			return "", "", ErrBadName
		}
	}
	return shown, strings.ToLower(password.SameLetters(shown)), nil
}

// List returns everybody, by name.
func (s *Service) List(ctx context.Context) ([]Account, error) {
	rows, err := s.read.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}
	accounts := make([]Account, len(rows))
	for i, a := range rows {
		accounts[i] = fromStore(a)
	}
	return accounts, nil
}

// CreateMember adds somebody with a first password, which they must change when
// they sign in.
func (s *Service) CreateMember(ctx context.Context, name, address, firstPassword string) (Account, error) {
	shown, key, err := cleanName(name)
	if err != nil {
		return Account{}, err
	}
	hash, err := s.hashNew(ctx, address, firstPassword)
	if err != nil {
		return Account{}, err
	}
	now := s.now().UnixMilli()
	a := store.Account{ID: rand.Text(), Name: shown, NameKey: key, Role: string(Member), MustChangePassword: 1, CreatedAt: now}
	err = s.write(ctx, func(q *store.Queries) error {
		if err := create(ctx, q, a); err != nil {
			return err
		}
		return q.SetPasswordHash(ctx, store.SetPasswordHashParams{AccountID: a.ID, Secret: hash, CreatedAt: now})
	})
	return fromStore(a), err
}

func create(ctx context.Context, q *store.Queries, a store.Account) error {
	if err := wantFreeName(ctx, q, a.NameKey, a.ID); err != nil {
		return err
	}
	return q.CreateAccount(ctx, store.CreateAccountParams(a))
}

// wantFreeName runs inside a write, so nobody can take the name in between.
func wantFreeName(ctx context.Context, q *store.Queries, key, id string) error {
	other, err := q.GetAccountByName(ctx, key)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && other.ID == id) {
		return nil
	}
	if err != nil {
		return err
	}
	return ErrNameTaken
}

// Rename changes the name of an account.
func (s *Service) Rename(ctx context.Context, id, name string) error {
	shown, key, err := cleanName(name)
	if err != nil {
		return err
	}
	return s.write(ctx, func(q *store.Queries) error {
		if err := wantFreeName(ctx, q, key, id); err != nil {
			return err
		}
		n, err := q.RenameAccount(ctx, store.RenameAccountParams{Name: shown, NameKey: key, ID: id})
		return wantOne(n, err)
	})
}

func wantOne(n int64, err error) error {
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// SetFirstPassword is for a member who forgot theirs. It ends their sessions.
func (s *Service) SetFirstPassword(ctx context.Context, id, address, firstPassword string) error {
	hash, err := s.hashNew(ctx, address, firstPassword)
	if err != nil {
		return err
	}
	return s.writeAndEnd(ctx, func(q *store.Queries) error {
		if err := wantMember(ctx, q, id); err != nil {
			return err
		}
		if err := q.SetMustChangePassword(ctx, store.SetMustChangePasswordParams{MustChangePassword: 1, ID: id}); err != nil {
			return err
		}
		return setPassword(ctx, q, id, hash, "", s.now())
	})
}

// DeleteMember deletes an account, but never its files. Whoever signed in to it
// through a remote access provider is refused from then on.
func (s *Service) DeleteMember(ctx context.Context, id string) error {
	return s.writeAndEnd(ctx, func(q *store.Queries) error {
		if err := wantMember(ctx, q, id); err != nil {
			return err
		}
		if err := s.refuseIdentities(ctx, q, id); err != nil {
			return err
		}
		n, err := q.DeleteAccount(ctx, id)
		return wantOne(n, err)
	})
}

// wantMember keeps these changes away from admins, who need acasa-hostd.
func wantMember(ctx context.Context, q *store.Queries, id string) error {
	a, err := q.GetAccount(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if Role(a.Role) != Member {
		return ErrIsAdmin
	}
	return nil
}

// setPassword saves a hash and ends all sessions, paired devices, and pending
// pairing sessions of the account (keeping only keepSession if non-empty).
func setPassword(ctx context.Context, q *store.Queries, account, hash, keepSession string, now time.Time) error {
	err := q.SetPasswordHash(ctx, store.SetPasswordHashParams{AccountID: account, Secret: hash, CreatedAt: now.UnixMilli()})
	if err != nil {
		return err
	}
	if err := q.DeleteAccountDevices(ctx, account); err != nil {
		return err
	}
	if err := q.DeleteAccountPairingSessions(ctx, account); err != nil {
		return err
	}
	return q.DeleteSessionsExcept(ctx, store.DeleteSessionsExceptParams{AccountID: account, Keep: keepSession})
}

// ChangePassword replaces the caller's own password and ends their other
// sessions. An admin's goes to acasa-hostd first, which checks the old one too.
func (s *Service) ChangePassword(ctx context.Context, who Session, address, oldPassword, newPassword string) error {
	_, oldHash, err := s.checkPassword(ctx, who.Account.Name, address, oldPassword)
	if err != nil {
		return err
	}
	if oldPassword == newPassword {
		return ErrSamePassword
	}
	if who.Account.Role == Admin {
		return s.changeAdminPassword(ctx, who, oldPassword, newPassword)
	}
	hash, err := s.hashNew(ctx, address, newPassword)
	if err != nil {
		return err
	}
	return s.writeAndEnd(ctx, func(q *store.Queries) error {
		p, err := q.GetPassword(ctx, who.Account.ID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && p.Secret != oldHash) { // an admin was faster
			return ErrWrongPassword
		}
		if err != nil {
			return err
		}
		if err := q.SetMustChangePassword(ctx, store.SetMustChangePasswordParams{MustChangePassword: 0, ID: who.Account.ID}); err != nil {
			return err
		}
		return setPassword(ctx, q, who.Account.ID, hash, who.ID, s.now())
	})
}

func (s *Service) hashNew(ctx context.Context, address, text string) (string, error) {
	release, err := s.guard.enter(ctx, address)
	if err != nil {
		return "", err
	}
	defer release()
	hash, err := password.Hash(text)
	switch {
	case errors.Is(err, password.ErrTooShort):
		return "", ErrPasswordTooShort
	case errors.Is(err, password.ErrTooLong):
		return "", ErrPasswordTooLong
	case errors.Is(err, password.ErrCommon):
		return "", ErrPasswordCommon
	}
	return hash, err
}

// FollowAdmins keeps the admins in step with acasa-hostd until ctx ends. After
// "sudo acasa admin reset", it signs the old admins out at once. It never makes
// somebody an admin and never deletes an account. The table is in
// docs/design/2026-12-24-accounts-and-sign-in.md.
func (s *Service) FollowAdmins(ctx context.Context) {
	const shortest, longest = time.Second, 30 * time.Second
	pause := shortest
	for ctx.Err() == nil {
		stream, err := s.host.WatchAdmins(ctx, &hostdv1.WatchAdminsRequest{})
		for err == nil {
			if _, err = stream.Recv(); err == nil {
				// The list may already be older than one that Claim has used, so
				// this only says that it is time to ask.
				err = s.syncAdmins(ctx)
				pause = shortest
			}
		}
		if ctx.Err() != nil {
			return
		}
		slog.Warn("the admins can't be compared with acasa-hostd, trying again", "error", err, "in", pause)
		select {
		case <-time.After(pause):
		case <-ctx.Done():
		}
		pause = min(2*pause, longest)
	}
}

func (s *Service) syncAdmins(ctx context.Context) error {
	s.admins.Lock()
	defer s.admins.Unlock()
	return s.syncAdminsLocked(ctx, Session{})
}

// syncAdminsLocked needs s.admins. It asks again each time, so an older list can
// never replace a newer one. changed is the session in which an admin has just
// changed their own password. It goes on, and so do the links of its account.
func (s *Service) syncAdminsLocked(ctx context.Context, changed Session) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	stream, err := s.host.WatchAdmins(ctx, &hostdv1.WatchAdminsRequest{})
	if err != nil {
		return fromHost(err)
	}
	res, err := stream.Recv()
	if err != nil {
		return fromHost(err)
	}
	hashes := map[string]string{}
	for _, a := range res.GetAdmins() {
		hashes[a.GetAccountId()] = a.GetPasswordHash()
	}
	return s.writeAndEnd(ctx, func(q *store.Queries) error {
		accounts, err := q.ListAccounts(ctx)
		if err != nil {
			return err
		}
		for _, a := range accounts {
			if Role(a.Role) != Admin {
				continue
			}
			keep := ""
			if a.ID == changed.Account.ID {
				keep = changed.ID
			}
			if err := s.syncAdmin(ctx, q, a.ID, hashes[a.ID], keep); err != nil {
				return err
			}
			delete(hashes, a.ID)
		}
		for id := range hashes {
			slog.Warn("acasa-hostd knows an admin that acasad doesn't. An old database may have come back. To start again, use: sudo acasa admin reset", "account", id)
		}
		return nil
	})
}

// syncAdmin gets an empty hash for an account that is no admin any more.
func (s *Service) syncAdmin(ctx context.Context, q *store.Queries, id, hash, keepSession string) error {
	p, err := q.GetPassword(ctx, id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if p.Secret == hash {
		return nil
	}
	if hash == "" || keepSession == "" {
		// Not a change by the admin in the browser. After a reset, whoever was
		// linked before must not come back through a remote access provider.
		if err := q.UnlinkAll(ctx, id); err != nil {
			return err
		}
	}
	if hash == "" {
		if err := q.DeletePasswordHash(ctx, id); err != nil {
			return err
		}
		if err := q.DeleteAccountDevices(ctx, id); err != nil {
			return err
		}
		if err := q.DeleteAccountPairingSessions(ctx, id); err != nil {
			return err
		}
		return q.DeleteSessionsExcept(ctx, store.DeleteSessionsExceptParams{AccountID: id})
	}
	return setPassword(ctx, q, id, hash, keepSession, s.now())
}
