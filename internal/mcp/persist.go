package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/mcp/store"
)

// NewWithDB creates an MCP Server backed by acasa's SQLite database and loads
// its persisted enabled state and SHA-256 hashed tokens.
func NewWithDB(ctx context.Context, db *database.DB) (*Server, error) {
	if db == nil {
		return nil, errors.New("mcp: database is required")
	}
	s := New()
	s.db = db

	q := store.New(db.Read())
	if row, err := q.GetSettings(ctx); err == nil {
		s.enabled = row.Enabled == 1
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("load mcp settings: %w", err)
	}

	rows, err := q.ListTokens(ctx)
	if err != nil {
		return nil, fmt.Errorf("load mcp tokens: %w", err)
	}
	for _, r := range rows {
		if len(r.TokenHash) != sha256.Size || scopeRank(r.Scope) < 0 {
			continue
		}
		var hash [32]byte
		copy(hash[:], r.TokenHash)
		s.tokens[r.ID] = storedToken{
			record: TokenRecord{
				ID:        r.ID,
				Label:     r.Label,
				Scope:     r.Scope,
				CreatedAt: time.UnixMilli(r.CreatedAt).UTC(),
			},
			hash: hash,
		}
	}
	return s, nil
}

// SetEnabledContext persists and updates whether the MCP server is enabled.
func (s *Server) SetEnabledContext(ctx context.Context, on bool) error {
	now := s.now().UTC()
	if s.db != nil {
		val := int64(0)
		if on {
			val = 1
		}
		if err := s.db.Write(ctx, func(tx *sql.Tx) error {
			return store.New(tx).UpsertSettings(ctx, store.UpsertSettingsParams{
				Enabled:   val,
				UpdatedAt: now.UnixMilli(),
			})
		}); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.enabled = on
	s.mu.Unlock()
	outcome := "disabled"
	if on {
		outcome = "enabled"
	}
	s.emitAudit(AuditEvent{Action: "set_enabled", Outcome: outcome})
	return nil
}

// CreateTokenContext generates a new random MCP token, persists only its
// SHA-256 hash when backed by SQLite, and returns the raw secret once.
func (s *Server) CreateTokenContext(ctx context.Context, label, scope string) (rawToken string, rec TokenRecord, err error) {
	if scopeRank(scope) < 0 {
		return "", TokenRecord{}, fmt.Errorf("invalid scope %q", scope)
	}
	cleanLabel := sanitizeLabel(label)
	rawToken = strings.ToLower(brand.Name) + "_mcp_" + rand.Text()
	sum := sha256.Sum256([]byte(rawToken))
	rec = TokenRecord{
		ID:        rand.Text(),
		Label:     cleanLabel,
		Scope:     scope,
		CreatedAt: s.now().UTC().Truncate(time.Millisecond),
	}

	s.mu.Lock()
	if len(s.tokens) >= maxTokens {
		s.mu.Unlock()
		return "", TokenRecord{}, errors.New("maximum number of MCP tokens reached")
	}
	s.mu.Unlock()

	if s.db != nil {
		if err := s.db.Write(ctx, func(tx *sql.Tx) error {
			return store.New(tx).InsertToken(ctx, store.InsertTokenParams{
				ID:        rec.ID,
				Label:     rec.Label,
				Scope:     rec.Scope,
				TokenHash: sum[:],
				CreatedAt: rec.CreatedAt.UnixMilli(),
			})
		}); err != nil {
			return "", TokenRecord{}, err
		}
	}

	s.mu.Lock()
	s.tokens[rec.ID] = storedToken{record: rec, hash: sum}
	s.mu.Unlock()
	s.emitAudit(AuditEvent{Action: "create_token", TokenID: rec.ID, Label: rec.Label, Scope: rec.Scope, Outcome: "ok"})
	return rawToken, rec, nil
}

// RevokeTokenContext deletes token id from SQLite (if configured) and memory immediately.
func (s *Server) RevokeTokenContext(ctx context.Context, id string) (bool, error) {
	if s.db != nil {
		var rows int64
		if err := s.db.Write(ctx, func(tx *sql.Tx) error {
			var err error
			rows, err = store.New(tx).DeleteToken(ctx, id)
			return err
		}); err != nil {
			return false, err
		}
		if rows == 0 {
			s.mu.Lock()
			delete(s.tokens, id)
			s.mu.Unlock()
			return false, nil
		}
	}
	s.mu.Lock()
	st, ok := s.tokens[id]
	if ok {
		delete(s.tokens, id)
	}
	s.mu.Unlock()
	if ok {
		s.emitAudit(AuditEvent{Action: "revoke_token", TokenID: st.record.ID, Label: st.record.Label, Scope: st.record.Scope, Outcome: "ok"})
	}
	return ok, nil
}
