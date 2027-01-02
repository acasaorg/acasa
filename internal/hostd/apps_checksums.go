package hostd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"

	"google.golang.org/grpc/codes"

	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/lists"
	"github.com/acasaorg/acasa/internal/release"
)

// appChecksums are those of the files of every version that this server accepted from
// the list on GitHub. So an app starts without the internet, and only with the same
// files. Like catalogue-seen.json, the file isn't in hostd/state: going back to an
// older acasa doesn't take the apps back.
type appChecksums struct {
	Format int                              `json:"format"`
	Apps   map[string]map[string]appDigests `json:"apps"` // by ID and version
}

const appChecksumsFile = "app-checksums.json"

func (s *Server) loadChecksumsLocked() (appChecksums, error) {
	all := appChecksums{Format: 1}
	err := readJSON(filepath.Join(s.dir, appChecksumsFile), &all)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err == nil && all.Format != 1 {
		err = errors.New("the checksums of the apps have an unknown format")
	}
	return all, err
}

// learnChecksums is only for what stands in the list from GitHub.
func (s *Server) learnChecksums(appID, version string, files appDigests) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.loadChecksumsLocked()
	if err != nil || all.Apps[appID][version] == files {
		return err
	}
	if all.Apps == nil {
		all.Apps = map[string]map[string]appDigests{}
	}
	if all.Apps[appID] == nil {
		all.Apps[appID] = map[string]appDigests{}
	}
	all.Apps[appID][version] = files
	text, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	return release.WriteFile(filepath.Join(s.dir, appChecksumsFile), append(text, '\n'), 0o600)
}

// checksumsOf says what the files of a version must be. An app from a backup of another
// server isn't known here yet, so it needs the list.
func (s *Server) checksumsOf(ctx context.Context, cfg AppConfig, action, appID, version string) (appDigests, error) {
	s.mu.Lock()
	all, err := s.loadChecksumsLocked()
	s.mu.Unlock()
	if err != nil {
		return appDigests{}, internal(err)
	}
	if files, ok := all.Apps[appID][version]; ok {
		return files, nil
	}
	list, err := s.listOfApps(ctx, cfg, action)
	if err != nil {
		return appDigests{}, err
	}
	rel, ok := list.Entry(appID, version)
	if !ok {
		return appDigests{}, refuse(codes.NotFound, "APP_NOT_FOUND", "the list has no such version of this app")
	}
	files := appDigests{ManifestSHA256: rel.ManifestSHA256, ComposeSHA256: rel.ComposeSHA256}
	if err := s.learnChecksums(appID, version, files); err != nil {
		return appDigests{}, mapDiskErr(err)
	}
	return files, nil
}

// withoutList says that nobody knows yet whether the files of an app are right. That
// can change with the next list.
func withoutList(err error) bool {
	return slices.Contains([]string{
		"LIST_MISSING", "LIST_ENDED", "APP_NOT_FOUND", "NO_CATALOGUE_KEY",
		"CATALOGUE_EXPIRED", "CATALOGUE_INVALID", "CATALOGUE_ROLLBACK", "CATALOGUE_UNTRUSTED",
	}, reasonOf(err))
}

// listOfApps returns the newest list from GitHub, and remembers its number and which
// versions it blocks.
func (s *Server) listOfApps(ctx context.Context, cfg AppConfig, action string) (*catalogue.VerifiedIndex, error) {
	if len(cfg.CatalogueKeys) == 0 {
		return nil, refuse(codes.FailedPrecondition, "NO_CATALOGUE_KEY", "this build trusts no app catalogue signing key")
	}
	text, err := s.newList(ctx, lists.Apps)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock() // from reading the number to writing it, so it never goes back
	seen, err := s.loadCatalogueSeenLocked()
	if err != nil {
		return nil, internal(err)
	}
	list, err := catalogue.VerifyIndexBytes(text, catalogue.VerifyOptions{
		TrustedKeys: cfg.CatalogueKeys, MinSequence: seen.MinSequence, Now: s.now,
	})
	if err != nil {
		reason, code := classifyCatalogueErr(err)
		s.recordRefusal(badCatalogue, action, details{"reason": reason})
		return nil, refuse(code, reason, "the list of apps can't be used")
	}
	blocked := list.BlockedMap()
	if list.Sequence() > seen.MinSequence || len(blocked) > 0 {
		seen.MinSequence = list.Sequence()
		seen.Blocked = catalogue.MergeBlocked(seen.Blocked, blocked)
		if err := s.saveCatalogueSeenLocked(seen); err != nil {
			return nil, mapDiskErr(err)
		}
	}
	return list, nil
}

func (s *Server) isBlocked(appID, version string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen, err := s.loadCatalogueSeenLocked()
	_, blocked := seen.Blocked[appID][catalogue.CanonicalVersion(version)]
	return blocked, err
}

func checksumsIn(texts [2][]byte) appDigests {
	sum := func(text []byte) string {
		s := sha256.Sum256(text)
		return hex.EncodeToString(s[:])
	}
	return appDigests{ManifestSHA256: sum(texts[0]), ComposeSHA256: sum(texts[1])}
}
