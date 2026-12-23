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
)

const (
	credentialsFile = "admin-credentials.json" //nolint:gosec // a file name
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
	ID         string `json:"id"` // for the audit log, which must not hold the code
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
	used   func(setupID string) bool // whether a setup code was used before
}

// openVault reads the files. What they mean together is a table in
// docs/design/2026-12-24-admin-proof.md. When it returns an error, the vault is
// damaged and still usable to say so.
func openVault(dir string, used func(setupID string) bool) (*vault, error) {
	v := &vault{dir: dir, used: used}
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
		if id == "" || a.PasswordHash == "" {
			return fmt.Errorf("%s holds an admin without a name or password", credentialsFile)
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
	if s.Format != fileFormat || s.ID == "" || len(s.CodeSHA256) != 2*sha256.Size {
		return s, fmt.Errorf("%s is damaged", setupFile)
	}
	if v.used(s.ID) { // an old state came back, for example from a backup
		return s, fmt.Errorf("the code in %s was used before", setupFile)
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

// checkCode returns the ID of the setup code if the code is right. It reads the
// file each time, because the installer can run again and make a new code while
// acasa-hostd is running.
func (v *vault) checkCode(code string) (setupID string, ok bool) {
	if v.state != waiting {
		return "", false
	}
	s, err := v.readSetup()
	if err != nil || subtle.ConstantTimeCompare([]byte(hashCode(code)), []byte(s.CodeSHA256)) != 1 {
		return "", false
	}
	return s.ID, true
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

// CreateSetupCode prepares a fresh server and returns the code that claims it.
// The installer calls it, and shows the code. It refuses when the server has or
// had an admin.
func CreateSetupCode(dir, auditDir string) (string, error) {
	log, err := openAuditLog(auditDir)
	if err != nil {
		return "", err
	}
	defer func() { _ = log.file.Close() }()
	v := vault{dir: dir}
	_, err = os.Lstat(v.path(credentialsFile))
	if !errors.Is(err, fs.ErrNotExist) || len(log.usedCodes) > 0 {
		return "", errors.New("this server was set up before. To get back in, use: sudo acasa admin reset")
	}
	return v.newCode()
}

// newCode saves a new code and returns it, such as K7QF-2MXP-9TRD.
func (v *vault) newCode() (string, error) {
	var code strings.Builder
	for i := range 12 {
		if i > 0 && i%4 == 0 {
			code.WriteByte('-')
		}
		code.WriteByte(codeAlphabet[randomBelow(len(codeAlphabet))])
	}
	s := setup{Format: fileFormat, ID: rand.Text(), CodeSHA256: hashCode(code.String())}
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
