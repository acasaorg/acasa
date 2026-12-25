package hostd

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/acasaorg/acasa/internal/password"
)

const (
	credentialsFile = "state/admin-credentials.json" //nolint:gosec // a file name
	setupFile       = "setup.json"
	fileFormat      = 1
)

// savedAdmins is the content of admin-credentials.json.
type savedAdmins struct {
	Format int              `json:"format"`
	Admins map[string]admin `json:"admins"` // by account ID
}

type admin struct {
	PasswordHash string `json:"password_hash"`
}

// setup is the content of setup.json.
type setup struct {
	Format     int    `json:"format"`
	CodeSHA256 string `json:"code_sha256"`
}

type setupState int

const (
	damaged setupState = iota // the zero value refuses everything
	waiting
	done
)

// vault holds the admins' credentials, in memory and on disk.
type vault struct {
	dir    string
	state  setupState
	admins map[string]admin
}

// openVault reads the files. What they mean together is a table in
// docs/design/2026-12-24-admin-proof.md. When it returns an error, the vault is
// damaged and still usable to say so.
func openVault(dir string) (*vault, error) {
	v := &vault{dir: dir}
	var c savedAdmins
	err := readJSON(v.path(credentialsFile), &c)
	switch {
	case err == nil:
		if err := c.check(); err != nil {
			return v, err
		}
		v.state, v.admins = done, c.Admins
		// Left behind by a crash during setup. The code no longer works, so a
		// failure here does no harm.
		_ = removeFile(v.path(setupFile))
		return v, nil
	case !errors.Is(err, fs.ErrNotExist):
		return v, fmt.Errorf("read %s: %w", credentialsFile, err)
	}

	if _, err := v.readSetup(); err != nil {
		return v, fmt.Errorf("there is no %s, and no setup code that works: %w", credentialsFile, err)
	}
	v.state = waiting
	return v, nil
}

func (c savedAdmins) check() error {
	if c.Format != fileFormat {
		return fmt.Errorf("%s has format %d, this version knows %d", credentialsFile, c.Format, fileFormat)
	}
	if len(c.Admins) == 0 {
		return fmt.Errorf("%s holds no admin", credentialsFile)
	}
	for id, a := range c.Admins {
		if !accountID.MatchString(id) || password.CheckFormat(a.PasswordHash) != nil {
			return fmt.Errorf("%s holds an admin with a damaged ID or password hash", credentialsFile)
		}
	}
	return nil
}

func (v *vault) path(name string) string { return filepath.Join(v.dir, name) }

func (v *vault) readSetup() (setup, error) {
	var s setup
	if err := readJSON(v.path(setupFile), &s); err != nil {
		return s, err
	}
	if s.Format != fileFormat || len(s.CodeSHA256) != 2*sha256.Size {
		return s, fmt.Errorf("%s is damaged", setupFile)
	}
	return s, nil
}

// setPassword saves the hash. An account that isn't an admin becomes one.
func (v *vault) setPassword(account, hash string) error {
	next := maps.Clone(v.admins)
	if next == nil {
		next = map[string]admin{}
	}
	next[account] = admin{PasswordHash: hash}
	return v.save(next)
}

func (v *vault) removeAdmin(account string) error {
	next := maps.Clone(v.admins)
	delete(next, account)
	return v.save(next)
}

func (v *vault) save(admins map[string]admin) error {
	c := savedAdmins{Format: fileFormat, Admins: admins}
	if err := c.check(); err != nil {
		return err
	}
	if err := replaceJSON(v.path(credentialsFile), c); err != nil {
		return err
	}
	v.admins, v.state = admins, done
	// From here on the credentials count, and the next start tries again.
	if err := removeFile(v.path(setupFile)); err != nil {
		slog.Warn("the used setup code could not be deleted", "error", err)
	}
	return nil
}

// checkCode reads the file each time, because the installer can run again and
// make a new code while acasa-hostd is running.
func (v *vault) checkCode(code string) bool {
	s, err := v.readSetup()
	return err == nil && subtle.ConstantTimeCompare([]byte(hashCode(code)), []byte(s.CodeSHA256)) == 1
}

// reset removes all admins, also damaged ones, and returns a new setup code.
func (v *vault) reset() (string, error) {
	// In this order, a crash in between leaves the admins as they were.
	code, err := v.newCode()
	if err != nil {
		return "", err
	}
	if err := removeFile(v.path(credentialsFile)); err != nil {
		return "", err
	}
	v.state, v.admins = waiting, nil
	return code, nil
}

// codeAlphabet has no characters that people confuse.
const codeAlphabet = "ABCDEFGHJKMNPQRSTVWXYZ23456789"

// ErrHasOwner says that a server doesn't need a setup code any more.
var ErrHasOwner = errors.New("this server was set up before. To get back in, use: sudo acasa admin reset")

// CreateSetupCode prepares a fresh server and returns the code that claims it.
// The installer calls it, and shows the code. It refuses when there are
// credentials, in any condition.
func CreateSetupCode(dir string) (string, error) {
	v := vault{dir: dir}
	if _, err := os.Lstat(v.path(credentialsFile)); !errors.Is(err, fs.ErrNotExist) {
		return "", ErrHasOwner
	}
	return v.newCode()
}

// newCode saves a new code and returns it, such as K7QF-2MXP-9TRD.
func (v *vault) newCode() (string, error) {
	// Everything in this folder, and nothing else, is copied and restored.
	if err := os.MkdirAll(filepath.Dir(v.path(credentialsFile)), 0o700); err != nil {
		return "", err
	}
	var code strings.Builder
	for i := range 12 {
		if i > 0 && i%4 == 0 {
			code.WriteByte('-')
		}
		code.WriteByte(codeAlphabet[randomBelow(len(codeAlphabet))])
	}
	s := setup{Format: fileFormat, CodeSHA256: hashCode(code.String())}
	return code.String(), replaceJSON(v.path(setupFile), s)
}

func randomBelow(n int) int {
	limit := 256 - 256%n // the rest would make some characters more likely
	for b := make([]byte, 1); ; {
		_, _ = rand.Read(b) // never fails, see its documentation
		if int(b[0]) < limit {
			return int(b[0]) % n
		}
	}
}

// hashCode ignores what people type differently: small letters, spaces, dashes.
func hashCode(code string) string {
	code = strings.NewReplacer("-", "", " ", "").Replace(strings.ToUpper(code))
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}
