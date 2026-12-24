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
	// longestSession ends a session that is in use, or a stolen token would work
	// forever.
	longestSession = 365 * 24 * time.Hour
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
	if a.MustChangePassword != 0 && s.now().Sub(time.UnixMilli(p.CreatedAt)) >= firstPasswordLifetime {
		return "", "", ErrPasswordExpired
	}
	return a.ID, hash, nil
}

// newSession signs an account in whose password has this hash. Checking a
// password takes a while, and it may have changed in the meantime.
func (s *Service) newSession(ctx context.Context, account, hash, client string) (token string, err error) {
	token = TokenPrefix + rand.Text() + rand.Text() // 256 bits
	now := s.now()
	err = s.write(ctx, func(q *store.Queries) error {
		p, err := q.GetPassword(ctx, account)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && p.Secret != hash) {
			return ErrWrongPassword
		}
		if err != nil {
			return err
		}
		err = q.DeleteOldSessions(ctx, store.DeleteOldSessionsParams{
			UsedBefore: now.Add(-SessionLifetime).UnixMilli(), CreatedBefore: now.Add(-longestSession).UnixMilli(),
		})
		if err != nil {
			return err
		}
		return q.CreateSession(ctx, store.CreateSessionParams{
			ID: rand.Text(), TokenHash: hashToken(token), AccountID: account, Client: cleanClient(client),
			CreatedAt: now.UnixMilli(), LastUsedAt: now.UnixMilli(),
		})
	})
	if err != nil {
		return "", err
	}
	return token, nil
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

// Authenticate returns the session that a token belongs to, or ErrSignedOut.
func (s *Service) Authenticate(ctx context.Context, token string) (Session, error) {
	now := s.now()
	row, err := s.read.GetSessionByToken(ctx, store.GetSessionByTokenParams{
		TokenHash: hashToken(token), UsedAfter: now.Add(-SessionLifetime).UnixMilli(), CreatedAfter: now.Add(-longestSession).UnixMilli(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrSignedOut
	}
	if err != nil {
		return Session{}, err
	}
	session := sessionFromStore(row.Session)
	session.Account = fromStore(row.Account)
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
	return Session{ID: row.ID, Client: row.Client, CreatedAt: time.UnixMilli(row.CreatedAt), LastUsedAt: time.UnixMilli(row.LastUsedAt)}
}

// Sessions lists where somebody is signed in, the last used one first.
func (s *Service) Sessions(ctx context.Context, account Account) ([]Session, error) {
	now := s.now()
	rows, err := s.read.ListSessions(ctx, store.ListSessionsParams{
		AccountID: account.ID, UsedAfter: now.Add(-SessionLifetime).UnixMilli(), CreatedAfter: now.Add(-longestSession).UnixMilli(),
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
	return s.write(ctx, func(q *store.Queries) error {
		n, err := q.DeleteSession(ctx, store.DeleteSessionParams{ID: id, AccountID: account.ID})
		return wantOne(n, err)
	})
}
