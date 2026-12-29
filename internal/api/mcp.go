package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/mcp"
)

// MCPToken is the public metadata of one MCP Bearer token (never the secret).
type MCPToken struct {
	ID        string    `json:"id"`
	Label     string    `json:"label"`
	Scope     string    `json:"scope" enum:"read,operate,admin"`
	CreatedAt time.Time `json:"created_at"`
}

// MCPStatus reports whether the /mcp server is enabled and lists active tokens.
type MCPStatus struct {
	Enabled bool       `json:"enabled"`
	Tokens  []MCPToken `json:"tokens"`
}

// MCPCreatedToken returns the raw MCP Bearer token once upon creation.
type MCPCreatedToken struct {
	Token  string   `json:"token" doc:"Bearer token secret. Shown once and never stored in plain text"`
	Record MCPToken `json:"record"`
}

func toMCPToken(r mcp.TokenRecord) MCPToken {
	return MCPToken{
		ID:        r.ID,
		Label:     r.Label,
		Scope:     r.Scope,
		CreatedAt: r.CreatedAt,
	}
}

func toMCPStatus(s *mcp.Server) MCPStatus {
	if s == nil {
		return MCPStatus{Tokens: []MCPToken{}}
	}
	recs := s.ListTokens()
	tokens := make([]MCPToken, len(recs))
	for i, rec := range recs {
		tokens[i] = toMCPToken(rec)
	}
	return MCPStatus{
		Enabled: s.Enabled(),
		Tokens:  tokens,
	}
}

func addMCP(r *routes) {
	add(r, admins, huma.Operation{
		OperationID: "get-mcp",
		Method:      http.MethodGet,
		Path:        "/api/v1/mcp",
		Summary:     "Read MCP server status and active token metadata",
	}, func(_ context.Context, _ *struct{}) (*struct{ Body MCPStatus }, error) {
		return &struct{ Body MCPStatus }{Body: toMCPStatus(r.MCP)}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "set-mcp",
		Method:      http.MethodPut,
		Path:        "/api/v1/mcp",
		Summary:     "Turn the MCP server on or off",
	}, func(ctx context.Context, in *struct {
		Body struct {
			Enabled bool `json:"enabled"`
		}
	},
	) (*struct{ Body MCPStatus }, error) {
		if r.MCP == nil {
			return nil, &Problem{status: http.StatusServiceUnavailable, Code: "mcp_unavailable"}
		}
		if err := r.MCP.SetEnabledContext(ctx, in.Body.Enabled); err != nil {
			return nil, err
		}
		return &struct{ Body MCPStatus }{Body: toMCPStatus(r.MCP)}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "create-mcp-token",
		Method:      http.MethodPost,
		Path:        "/api/v1/mcp/tokens",
		Summary:     "Create a new scoped MCP Bearer token",
	}, func(ctx context.Context, in *struct {
		Body struct {
			Label string `json:"label" maxLength:"64"`
			Scope string `json:"scope" enum:"read,operate,admin"`
		}
	},
	) (*struct{ Body MCPCreatedToken }, error) {
		if r.MCP == nil {
			return nil, &Problem{status: http.StatusServiceUnavailable, Code: "mcp_unavailable"}
		}
		raw, rec, err := r.MCP.CreateTokenContext(ctx, in.Body.Label, in.Body.Scope)
		if err != nil {
			return nil, &Problem{status: http.StatusBadRequest, Code: "bad_request", Details: []string{err.Error()}}
		}
		return &struct{ Body MCPCreatedToken }{
			Body: MCPCreatedToken{Token: raw, Record: toMCPToken(rec)},
		}, nil
	})

	add(r, admins, huma.Operation{
		OperationID: "revoke-mcp-token",
		Method:      http.MethodDelete,
		Path:        "/api/v1/mcp/tokens/{id}",
		Summary:     "Revoke an MCP Bearer token immediately",
	}, func(ctx context.Context, in *struct {
		ID string `path:"id"`
	},
	) (*struct{}, error) {
		if r.MCP == nil {
			return nil, &Problem{status: http.StatusServiceUnavailable, Code: "mcp_unavailable"}
		}
		ok, err := r.MCP.RevokeTokenContext(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, &Problem{status: http.StatusNotFound, Code: "not_found"}
		}
		return nil, nil
	})
}
