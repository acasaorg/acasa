package hostd

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/release"
)

const (
	appsStateFile     = "apps.json"
	catalogueSeenFile = "catalogue-seen.json"
	appMetaDirName    = ".acasa"
	appMetaFileName   = "app.json"
	appResolvedName   = "resolved.yaml"
	appStagePrefix    = ".acasa-new-"
	appRemovePrefix   = ".acasa-rm-"
	appEmptyPrefix    = ".acasa-empty-"
)

// appMeta is stored at /var/lib/acasa/apps/<id>/.acasa/app.json and travels
// with backups and rollbacks. It is the single source of truth for whether an
// app exists on disk and whether its first install ever finished.
type appMeta struct {
	Format       int               `json:"format"`
	App          string            `json:"app"`
	Version      string            `json:"version"`
	Secrets      map[string]string `json:"secrets"`
	EverFinished bool              `json:"ever_finished"`
	Digests      appDigests        `json:"digests"`
}

type appDigests struct {
	ManifestSHA256 string `json:"manifest_sha256"`
	ComposeSHA256  string `json:"compose_sha256"`
}

// hostAppsState is stored directly in /var/lib/acasa/hostd/apps.json (outside
// hostd/state/) so server-local port assignments never travel to another server
// and never collide with backup/self-update state rules.
type hostAppsState struct {
	Format int                      `json:"format"`
	Apps   map[string]hostAppRecord `json:"apps"`
}

type hostAppRecord struct {
	HostPort     uint16 `json:"host_port"`
	DesiredState string `json:"desired_state"` // "running", "stopped", "removed"
}

// catalogueSeen is stored directly in /var/lib/acasa/hostd/catalogue-seen.json
// (outside hostd/state/) so self-update rollbacks cannot roll back anti-rollback
// sequence numbers or forget newly learned blocked versions.
type catalogueSeen struct {
	Format      int                          `json:"format"`
	MinSequence uint64                       `json:"min_sequence"`
	Blocked     map[string]map[string]string `json:"blocked,omitempty"`
}

func (s *Server) appsStatePath() string     { return filepath.Join(s.dir, appsStateFile) }
func (s *Server) catalogueSeenPath() string { return filepath.Join(s.dir, catalogueSeenFile) }

func (s *Server) loadHostAppsLocked() (hostAppsState, error) {
	st := hostAppsState{Format: 1, Apps: map[string]hostAppRecord{}}
	raw, err := os.ReadFile(s.appsStatePath())
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, err
	}
	if st.Format != 1 {
		return st, fmt.Errorf("unsupported apps state format %d", st.Format)
	}
	if st.Apps == nil {
		st.Apps = map[string]hostAppRecord{}
	}
	return st, nil
}

func (s *Server) saveHostAppsLocked(st hostAppsState) error {
	st.Format = 1
	if st.Apps == nil {
		st.Apps = map[string]hostAppRecord{}
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return release.WriteFile(s.appsStatePath(), append(data, '\n'), 0o600)
}

func (s *Server) loadCatalogueSeenLocked() (catalogueSeen, error) {
	st := catalogueSeen{Format: 1}
	raw, err := os.ReadFile(s.catalogueSeenPath())
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, err
	}
	if st.Format != 1 {
		return st, fmt.Errorf("unsupported catalogue seen format %d", st.Format)
	}
	return st, nil
}

func (s *Server) saveCatalogueSeenLocked(st catalogueSeen) error {
	st.Format = 1
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return release.WriteFile(s.catalogueSeenPath(), append(data, '\n'), 0o600)
}

func readAppMeta(appDir string) (appMeta, bool, error) {
	path := filepath.Join(appDir, appMetaDirName, appMetaFileName)
	raw, err := os.ReadFile(path) //nolint:gosec // validated appDir
	if errors.Is(err, fs.ErrNotExist) {
		// Distinguish "app does not exist" from "app folder exists without app.json".
		if _, statErr := os.Lstat(appDir); errors.Is(statErr, fs.ErrNotExist) {
			return appMeta{}, false, nil
		}
		return appMeta{}, true, errors.New("app folder is missing app.json")
	}
	if err != nil {
		return appMeta{}, true, err
	}
	var m appMeta
	if err := json.Unmarshal(raw, &m); err != nil {
		return appMeta{}, true, err
	}
	if m.Format != 1 || m.App == "" || m.Version == "" {
		return appMeta{}, true, errors.New("invalid app.json")
	}
	return m, true, nil
}

func writeAppMeta(appDir string, m appMeta, skipChown bool) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeRootFile(filepath.Join(appDir, appMetaDirName, appMetaFileName), append(data, '\n'), 0o600, skipChown)
}

func writeRootFile(path string, data []byte, mode fs.FileMode, skipChown bool) error {
	if err := release.WriteFile(path, data, mode); err != nil {
		return err
	}
	if !skipChown && os.Geteuid() == 0 {
		if err := os.Lchown(path, 0, 0); err != nil {
			return err
		}
	}
	return syncFolder(filepath.Dir(path))
}

func makeDirOwned(path string, mode fs.FileMode, skipChown bool) error {
	if !skipChown && os.Geteuid() == 0 {
		return release.MakeFolder(path, mode, 0, 0)
	}
	if err := os.Mkdir(path, mode); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0) //nolint:gosec // our own path
	if err != nil {
		return err
	}
	return errors.Join(f.Chmod(mode), f.Close())
}

func stageNewAppDir(appsDir, appID string, dataDirs []string, meta appMeta, envRaw, manifestRaw, composeRaw, resolvedYAML []byte, skipChown bool) error {
	stage := filepath.Join(appsDir, appStagePrefix+appID+"-"+strings.ToLower(rand.Text()))
	if err := makeDirOwned(stage, 0o700, skipChown); err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(stage)
		}
	}()

	if err := populateAppDir(stage, dataDirs, meta, envRaw, manifestRaw, composeRaw, resolvedYAML, skipChown); err != nil {
		return err
	}
	if err := syncFolder(stage); err != nil {
		return err
	}

	target := filepath.Join(appsDir, appID)
	if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, target, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	cleanup = false
	return syncFolder(appsDir)
}

func updateExistingAppDir(appDir string, dataDirs []string, meta appMeta, envRaw, manifestRaw, composeRaw, resolvedYAML []byte, skipChown bool) error {
	if err := makeDirOwned(appDir, 0o700, skipChown); err != nil {
		return err
	}
	if err := populateAppDir(appDir, dataDirs, meta, envRaw, manifestRaw, composeRaw, resolvedYAML, skipChown); err != nil {
		return err
	}
	return syncFolder(appDir)
}

func populateAppDir(appDir string, dataDirs []string, meta appMeta, envRaw, manifestRaw, composeRaw, resolvedYAML []byte, skipChown bool) error {
	acasaDir := filepath.Join(appDir, appMetaDirName)
	catRoot := filepath.Join(acasaDir, "catalogue")
	catDir := filepath.Join(catRoot, meta.Version)
	for _, d := range []string{acasaDir, catRoot, catDir} {
		if err := makeDirOwned(d, 0o700, skipChown); err != nil {
			return err
		}
	}
	// Store raw signed payloads verbatim (never re-marshaled) so StartApp
	// verifies identical SHA-256 digests offline.
	if err := writeRootFile(filepath.Join(catDir, "envelope.json"), envRaw, 0o600, skipChown); err != nil {
		return err
	}
	if err := writeRootFile(filepath.Join(catDir, "manifest.json"), manifestRaw, 0o600, skipChown); err != nil {
		return err
	}
	if err := writeRootFile(filepath.Join(catDir, "compose.yaml"), composeRaw, 0o600, skipChown); err != nil {
		return err
	}
	if err := syncFolder(catRoot); err != nil {
		return err
	}
	if err := writeRootFile(filepath.Join(acasaDir, appResolvedName), resolvedYAML, 0o600, skipChown); err != nil {
		return err
	}
	if err := writeAppMeta(appDir, meta, skipChown); err != nil {
		return err
	}
	for _, name := range dataDirs {
		// Explicit 0755 overrides acasa-hostd's UMask=0077 so container UIDs can access it.
		if err := makeDirOwned(filepath.Join(appDir, name), 0o755, skipChown); err != nil {
			return err
		}
	}
	return nil
}

// emptyDeclaredDataFolders resets declared data directories of an unfinished
// first install by verifying each is a real directory, renaming it aside,
// creating a fresh 0755 directory, syncing, and removing the renamed tree
// (os.RemoveAll never follows symlinks).
func emptyDeclaredDataFolders(appDir string, dataDirs []string, skipChown bool) error {
	for _, name := range dataDirs {
		target := filepath.Join(appDir, name)
		info, err := os.Lstat(target)
		if errors.Is(err, fs.ErrNotExist) {
			if err := makeDirOwned(target, 0o755, skipChown); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("data entry %q is not a real directory", name)
		}
		aside := filepath.Join(appDir, appEmptyPrefix+name+"-"+strings.ToLower(rand.Text()))
		if err := unix.Renameat2(unix.AT_FDCWD, target, unix.AT_FDCWD, aside, unix.RENAME_NOREPLACE); err != nil {
			return err
		}
		if err := makeDirOwned(target, 0o755, skipChown); err != nil {
			return err
		}
		if err := syncFolder(appDir); err != nil {
			return err
		}
		if err := os.RemoveAll(aside); err != nil {
			return err
		}
	}
	return syncFolder(appDir)
}

func removeAppDirAtomically(appsDir, appID string) error {
	target := filepath.Join(appsDir, appID)
	aside := filepath.Join(appsDir, appRemovePrefix+appID+"-"+strings.ToLower(rand.Text()))
	if err := unix.Renameat2(unix.AT_FDCWD, target, unix.AT_FDCWD, aside, unix.RENAME_NOREPLACE); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := syncFolder(appsDir); err != nil {
		return err
	}
	if err := os.RemoveAll(aside); err != nil {
		return err
	}
	return syncFolder(appsDir)
}

func sweepAppLeftovers(appsDir, appID string) {
	for _, prefix := range []string{appStagePrefix + appID + "-", appRemovePrefix + appID + "-"} {
		matches, err := filepath.Glob(filepath.Join(appsDir, prefix+"*"))
		if err != nil {
			continue
		}
		for _, m := range matches {
			_ = os.RemoveAll(m)
		}
	}
	if matches, err := filepath.Glob(filepath.Join(appsDir, appID, appEmptyPrefix+"*")); err == nil {
		for _, m := range matches {
			_ = os.RemoveAll(m)
		}
	}
}

// sweepAllAppLeftovers removes staging, pending-removal, and pending-empty
// directories left behind by a power cut before acasa-hostd restarted.
func sweepAllAppLeftovers(appsDir string) {
	entries, err := os.ReadDir(appsDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, appStagePrefix) || strings.HasPrefix(name, appRemovePrefix) {
			_ = os.RemoveAll(filepath.Join(appsDir, name))
			continue
		}
		if e.IsDir() && validAppID.MatchString(name) {
			if matches, err := filepath.Glob(filepath.Join(appsDir, name, appEmptyPrefix+"*")); err == nil {
				for _, m := range matches {
					_ = os.RemoveAll(m)
				}
			}
		}
	}
}
