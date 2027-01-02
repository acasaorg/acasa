package provider

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Approval is the one network that an admin has approved with their password. Only
// acasa-hostd writes it, so somebody who has taken over acasad can't bring this server
// into a network of their own.
type Approval struct {
	ID     string `json:"id"` // another one each time that an admin turns it on
	Server string `json:"server"`
	Name   string `json:"name"`
	KeySum string `json:"key_sha256"` // empty when a person signs in on a page
}

// ReadApproval reads the file from acasa-hostd.
func ReadApproval(path string) (*Approval, error) {
	text, err := os.ReadFile(path) //nolint:gosec // a flag of the unit
	if err != nil {
		return nil, err
	}
	var a Approval
	if err := json.Unmarshal(text, &a); err != nil {
		return nil, fmt.Errorf("the approval can't be read: %w", err)
	}
	if a.ID == "" || a.Server == "" || a.Name == "" {
		return nil, errors.New("the approval has no id, no server or no name")
	}
	return &a, nil
}

// allows compares a request with the approval. After the server has joined, nobody
// needs the key again. Before that, a request without the approved key would give a
// page to sign in, and somebody who has taken over acasad could use their own account.
func (a *Approval) allows(server, name, key string, joined bool) error {
	if a == nil {
		return nil
	}
	if server != a.Server || name != a.Name || key == "" && a.KeySum != "" && !joined ||
		key != "" && subtle.ConstantTimeCompare([]byte(sumOf(key)), []byte(a.KeySum)) != 1 {
		return status.Error(codes.PermissionDenied, "no admin has approved this connection")
	}
	return nil
}

func sumOf(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}
