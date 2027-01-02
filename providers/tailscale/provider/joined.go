package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// joinedFile has the ID of the approval with which the main node has joined.
const joinedFile = "joined-with"

// machineKey is what tsnet calls the key that stays the same for every account. A
// network knows a device again by it, so the name doesn't become acasa-1.
const machineKey = "_machinekey"

// Joined says whether the node has an identity from the current approval.
func (b *TSNetBackend) Joined() bool {
	if b.approval == "" {
		return true
	}
	id, err := os.ReadFile(filepath.Join(b.stateDir, joinedFile))
	return err == nil && string(id) == b.approval
}

// hasJoined is for the moment in which the network has let the node in.
func (b *TSNetBackend) hasJoined() error {
	if b.approval == "" || b.Joined() {
		return nil
	}
	return os.WriteFile(filepath.Join(b.stateDir, joinedFile), []byte(b.approval), 0o600)
}

// forgetOther removes what an earlier approval has led to. tsnet ignores a new key as
// long as it has an identity, and would bring the server back into the old network.
func (b *TSNetBackend) forgetOther() error {
	if b.Joined() {
		return nil
	}
	if err := os.RemoveAll(filepath.Join(b.stateDir, "apps")); err != nil {
		return err
	}
	main := filepath.Join(b.stateDir, "main")
	var state map[string][]byte
	if text, err := os.ReadFile(filepath.Join(main, "tailscaled.state")); err == nil { //nolint:gosec // our own folder
		_ = json.Unmarshal(text, &state) // without a key, it is a new device
	}
	if err := os.RemoveAll(main); err != nil {
		return err
	}
	if err := ensurePrivateDir(main); err != nil || len(state[machineKey]) == 0 {
		return err
	}
	text, err := json.Marshal(map[string][]byte{machineKey: state[machineKey]})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(main, "tailscaled.state"), text, 0o600)
}
