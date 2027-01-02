package accounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/acasaorg/acasa/internal/accounts/store"
	"github.com/acasaorg/acasa/internal/password"
)

const (
	// SessionLifetime is how long a session lasts without being used.
	SessionLifetime = 30 * 24 * time.Hour
	// LongestSession ends a session that is in use, or a stolen token would work
	// forever.
	LongestSession = 365 * 24 * time.Hour
	// firstPasswordLifetime is how long a password works that an admin chose.
	firstPasswordLifetime = 7 * 24 * time.Hour
	// touchEvery limits how often a use is written to the disk.
	touchEvery = time.Hour
	maxClient  = 200

	// TokenPrefix lets the gateway tell our tokens from those of the apps.
	TokenPrefix = "acasa_"
)

// Session is one browser or app in which somebody is signed in.
type Session struct {
	ID         string // safe to show, unlike the token
	Account    Account
	Client     string
	Provider   string // the remote access provider it began through, or empty
	CreatedAt  time.Time
	LastUsedAt time.Time
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// SignIn checks a name and password, and returns the token of a new session.
// The address says who has to wait after wrong passwords.
func (s *Service) SignIn(ctx context.Context, name, address, text, client string) (token string, err error) {
	account, hash, err := s.checkPassword(ctx, name, address, text)
	if err != nil {
		return "", err
	}
	return s.newSession(ctx, account, hash, client)
}

// VerifyPassword checks that text matches account's current password (and
// refuses accounts that must change their first password) using the same
// rate-limiting guard as SignIn. The returned confirm function re-verifies
// inside the caller's SQLite write transaction that the password did not change
// and must_change_password was not set while Argon2id was running.
func (s *Service) VerifyPassword(ctx context.Context, account Account, address, text string) (func(context.Context, *sql.Tx) error, error) {
	id, hash, err := s.checkPassword(ctx, account.Name, address, text)
	if err != nil {
		return nil, err
	}
	if id != account.ID {
		return nil, ErrWrongPassword
	}
	a, err := s.read.GetAccount(ctx, account.ID)
	if err != nil {
		return nil, err
	}
	if a.MustChangePassword != 0 {
		return nil, ErrWrongPassword
	}
	return func(txCtx context.Context, tx *sql.Tx) error {
		q := store.New(tx)
		cur, err := q.GetAccount(txCtx, account.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrWrongPassword
		}
		if err != nil {
			return err
		}
		if cur.MustChangePassword != 0 {
			return ErrWrongPassword
		}
		return wantPassword(txCtx, q, account.ID, hash)
	}, nil
}

// checkPassword returns the account, and the hash that the password matched.
func (s *Service) checkPassword(ctx context.Context, name, address, text string) (account, hash string, err error) {
	_, key, err := cleanName(name)
	if err != nil {
		return "", "", ErrWrongPassword
	}
	if wait := s.guard.wait(address, key); wait > 0 {
		return "", "", &Error{Code: ErrWait.Code, Wait: wait}
	}
	release, err := s.guard.enter(ctx, address)
	if err != nil {
		return "", "", err
	}
	defer release()

	hash = s.guard.nobody
	a, err := s.read.GetAccountByName(ctx, key)
	var p store.GetPasswordRow
	if err == nil {
		p, err = s.read.GetPassword(ctx, a.ID)
	}
	switch {
	case err == nil:
		hash = p.Secret
	case !errors.Is(err, sql.ErrNoRows):
		return "", "", err
	}
	right, checkErr := password.Check(text, hash)
	if checkErr != nil {
		return "", "", checkErr
	}
	if !right || err != nil {
		s.guard.wrong(address, key)
		return "", "", ErrWrongPassword
	}
	s.guard.right(address, key)
	if s.firstPasswordExpired(a, p.CreatedAt) {
		return "", "", ErrPasswordExpired
	}
	return a.ID, hash, nil
}

func (s *Service) firstPasswordExpired(a store.Account, chosenAt int64) bool {
	return a.MustChangePassword != 0 && s.now().Sub(time.UnixMilli(chosenAt)) >= firstPasswordLifetime
}

// newSession signs an account in whose password has this hash. Checking a
// password takes a while, and it may have changed in the meantime.
func (s *Service) newSession(ctx context.Context, account, hash, client string) (token string, err error) {
	err = s.write(ctx, func(q *store.Queries) error {
		if err := wantPassword(ctx, q, account, hash); err != nil {
			return err
		}
		token, err = s.createSession(ctx, q, account, client, "", "")
		return err
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// createSession runs inside a write that has checked who this is. The provider
// and identity are empty after a password.
func (s *Service) createSession(ctx context.Context, q *store.Queries, account, client, provider, identity string) (token string, err error) {
	now := s.now()
	err = q.DeleteOldSessions(ctx, store.DeleteOldSessionsParams{
		UsedBefore: now.Add(-SessionLifetime).UnixMilli(), CreatedBefore: now.Add(-LongestSession).UnixMilli(),
	})
	if err != nil {
		return "", err
	}
	if provider != "" {
		// Unlike a password, this costs nothing, so it needs a limit.
		err = q.DeleteSessionsBeyond(ctx, store.DeleteSessionsBeyondParams{Provider: provider, Subject: identity, Keep: maxPeerSessions - 1})
		if err != nil {
			return "", err
		}
	}
	token = TokenPrefix + rand.Text() + rand.Text() // 256 bits
	return token, q.CreateSession(ctx, store.CreateSessionParams{
		ID: rand.Text(), TokenHash: hashToken(token), AccountID: account, Client: cleanClient(client),
		CreatedAt: now.UnixMilli(), LastUsedAt: now.UnixMilli(), Provider: provider, Subject: identity,
	})
}

// cleanClient shortens what a browser says about itself.
func cleanClient(client string) string {
	client = strings.ToValidUTF8(client, "")
	for len(client) > maxClient {
		_, size := utf8.DecodeLastRuneInString(client)
		client = client[:len(client)-size]
	}
	return client
}

// Authenticate returns the session that a token belongs to, or ErrSignedOut. It
// never accepts one that began through a remote access provider.
func (s *Service) Authenticate(ctx context.Context, token string) (Session, error) {
	return s.authenticate(ctx, token, nil)
}

// AuthenticatePeer is Authenticate for a request that came through a provider.
// A session that began there works only for the same person or device, only while
// they are linked, and only while an admin allows it.
func (s *Service) AuthenticatePeer(ctx context.Context, token string, p Peer) (Session, error) {
	return s.authenticate(ctx, token, &p)
}

// stillThere checks a session that began through a provider.
func (s *Service) stillThere(ctx context.Context, row store.Session, p *Peer) error {
	if p == nil {
		return ErrSignedOut
	}
	peer, err := p.check()
	if err != nil || peer.Provider != row.Provider || peer.id() != row.Subject {
		return ErrSignedOut
	}
	_, err = allowed(ctx, s.read, peer)
	var a store.Account
	if err == nil {
		a, err = linked(ctx, s.read, peer)
	}
	var known *Error
	if errors.As(err, &known) || (err == nil && a.ID != row.AccountID) {
		return ErrSignedOut
	}
	return err
}

func (s *Service) authenticate(ctx context.Context, token string, p *Peer) (Session, error) {
	now := s.now()
	row, err := s.read.GetSessionByToken(ctx, store.GetSessionByTokenParams{
		TokenHash: hashToken(token), UsedAfter: now.Add(-SessionLifetime).UnixMilli(), CreatedAfter: now.Add(-LongestSession).UnixMilli(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrSignedOut
	}
	if err != nil {
		return Session{}, err
	}
	if row.Session.Provider != "" {
		if err := s.stillThere(ctx, row.Session, p); err != nil {
			return Session{}, err
		}
	}
	session := sessionFromStore(row.Session)
	session.Account = fromStore(row.Account)
	if session.Provider != "" {
		// That is about a password which this session didn't use.
		session.Account.MustChangePassword = false
	}
	if now.Sub(session.LastUsedAt) >= touchEvery {
		// A full disk must not keep people out, least of all the admin.
		ctx, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		err := s.write(ctx, func(q *store.Queries) error {
			return q.TouchSession(ctx, store.TouchSessionParams{LastUsedAt: now.UnixMilli(), ID: session.ID})
		})
		if err != nil {
			slog.Warn("the last use of a session can't be saved", "error", err)
			return session, nil
		}
		session.LastUsedAt = now
	}
	return session, nil
}

func sessionFromStore(row store.Session) Session {
	return Session{ID: row.ID, Client: row.Client, Provider: row.Provider, CreatedAt: time.UnixMilli(row.CreatedAt), LastUsedAt: time.UnixMilli(row.LastUsedAt)}
}

// Sessions lists where somebody is signed in, the last used one first.
func (s *Service) Sessions(ctx context.Context, account Account) ([]Session, error) {
	now := s.now()
	rows, err := s.read.ListSessions(ctx, store.ListSessionsParams{
		AccountID: account.ID, UsedAfter: now.Add(-SessionLifetime).UnixMilli(), CreatedAfter: now.Add(-LongestSession).UnixMilli(),
	})
	if err != nil {
		return nil, err
	}
	sessions := make([]Session, len(rows))
	for i, row := range rows {
		sessions[i] = sessionFromStore(row)
		sessions[i].Account = account
	}
	return sessions, nil
}

// EndSession signs somebody out in one place. It only finds their own sessions.
func (s *Service) EndSession(ctx context.Context, account Account, id string) error {
	return s.writeAndEnd(ctx, func(q *store.Queries) error {
		n, err := q.DeleteSession(ctx, store.DeleteSessionParams{ID: id, AccountID: account.ID})
		return wantOne(n, err)
	})
}

// EndTokens ends the sessions of these tokens, whoever they belong to. Whoever
// has a token may use it, so may end it too.
func (s *Service) EndTokens(ctx context.Context, tokens []string) error {
	if len(tokens) == 0 {
		return nil
	}
	return s.writeAndEnd(ctx, func(q *store.Queries) error {
		for _, token := range tokens {
			if err := q.DeleteSessionByToken(ctx, hashToken(token)); err != nil {
				return err
			}
		}
		return nil
	})
}
