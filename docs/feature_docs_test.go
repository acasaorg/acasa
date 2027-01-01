package docs_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var statusLineRe = regexp.MustCompile(`^Status: (Planned|Partial|Shipped) · .+ · Risk: (Red|Yellow|Green) · Code: (.+)$`)

func TestEveryDocIsInIndex(t *testing.T) {
	if err := checkDocsIndex("."); err != nil {
		t.Fatal(err)
	}
}

func checkDocsIndex(docsDir string) error {
	indexBytes, err := os.ReadFile(filepath.Join(docsDir, "README.md")) //nolint:gosec // reads repository docs index
	if err != nil {
		return fmt.Errorf("read docs/README.md: %w", err)
	}
	index := string(indexBytes)

	var missing []string
	err = filepath.WalkDir(docsDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Ext(path) != ".md" {
			return nil
		}
		rel, err := filepath.Rel(docsDir, path)
		if err != nil {
			return err
		}
		if rel == "README.md" {
			return nil
		}
		link := "](" + filepath.ToSlash(rel) + ")"
		if !strings.Contains(index, link) {
			missing = append(missing, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("walk docs: %w", err)
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("docs not listed in docs/README.md: %v", missing)
	}
	return nil
}

func TestEveryFeatureFolderHasArchitectureDoc(t *testing.T) {
	if err := checkFeatureDocs(".."); err != nil {
		t.Fatal(err)
	}
}

func checkFeatureDocs(repoRoot string) error {
	archDir := filepath.Join(repoRoot, "docs", "architecture")
	entries, err := os.ReadDir(archDir)
	if err != nil {
		return fmt.Errorf("read %s: %w", archDir, err)
	}

	covered := map[string]string{}
	var errs []string

	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".md" {
			continue
		}
		docPath := filepath.Join(archDir, e.Name())
		data, err := os.ReadFile(docPath) //nolint:gosec // reads repository docs
		if err != nil {
			return err
		}
		codes, ok := parseArchitectureStatusCodes(string(data))
		if !ok {
			errs = append(errs, fmt.Sprintf("docs/architecture/%s: missing valid 'Status: ... · Risk: ... · Code: ...' line", e.Name()))
			continue
		}
		for _, c := range codes {
			covered[c] = e.Name()
		}
	}

	for _, group := range []struct {
		dir    string
		prefix string
	}{
		{filepath.Join(repoRoot, "internal"), "internal/"},
		{filepath.Join(repoRoot, "web", "src", "features"), "web/src/features/"},
	} {
		dirs, err := os.ReadDir(group.dir)
		if err != nil {
			return fmt.Errorf("read %s: %w", group.dir, err)
		}
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			ref := group.prefix + d.Name()
			if _, ok := covered[ref]; !ok {
				errs = append(errs, fmt.Sprintf("%s is not listed in the Code: header of any docs/architecture/*.md", ref))
			}
		}
	}

	if len(errs) > 0 {
		slices.Sort(errs)
		return fmt.Errorf("architecture doc coverage check failed:\n- %s", strings.Join(errs, "\n- "))
	}
	return nil
}

func parseArchitectureStatusCodes(content string) ([]string, bool) {
	lines := strings.Split(content, "\n")
	for i := 1; i < min(len(lines), 4); i++ {
		m := statusLineRe.FindStringSubmatch(strings.TrimSpace(lines[i]))
		if m == nil {
			continue
		}
		raw := strings.TrimSpace(m[3])
		if raw == "none" || strings.HasPrefix(raw, "none,") || strings.HasPrefix(raw, "none ") {
			return nil, true
		}
		parts := strings.Split(raw, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(p), "/"))
			if p != "" {
				out = append(out, p)
			}
		}
		if len(out) == 0 {
			return nil, false
		}
		return out, true
	}
	return nil, false
}

func TestCheckFeatureDocsDetectsMissingDocAndBadStatus(t *testing.T) {
	t.Parallel()

	t.Run("missing feature doc fails", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		mustWrite(t, filepath.Join(tmp, "docs/architecture/foo.md"), "# Foo\n\nStatus: Shipped · Step 1 · Risk: Green · Code: internal/foo, web/src/features/foo\n")
		for _, dir := range []string{"internal/foo", "internal/bar", "web/src/features/foo"} {
			if err := os.MkdirAll(filepath.Join(tmp, dir), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		err := checkFeatureDocs(tmp)
		if err == nil || !strings.Contains(err.Error(), "internal/bar") {
			t.Fatalf("err = %v, want internal/bar missing", err)
		}
	})

	t.Run("bad status line or empty Code fails", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		mustWrite(t, filepath.Join(tmp, "docs/architecture/bad.md"), "# Bad\n\nStatus: Draft\n")
		mustWrite(t, filepath.Join(tmp, "docs/architecture/empty.md"), "# Empty\n\nStatus: Shipped · Step 1 · Risk: Green · Code: , /\n")
		for _, dir := range []string{"internal", "web/src/features"} {
			if err := os.MkdirAll(filepath.Join(tmp, dir), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		err := checkFeatureDocs(tmp)
		if err == nil || !strings.Contains(err.Error(), "docs/architecture/bad.md") || !strings.Contains(err.Error(), "docs/architecture/empty.md") {
			t.Fatalf("err = %v, want bad.md and empty.md status errors", err)
		}
	})

	t.Run("unlisted doc fails index check", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		mustWrite(t, filepath.Join(tmp, "README.md"), "# Index\n- [A](a.md)\n")
		mustWrite(t, filepath.Join(tmp, "a.md"), "# A\n")
		mustWrite(t, filepath.Join(tmp, "orphan.md"), "# Orphan\n")
		err := checkDocsIndex(tmp)
		if err == nil || !strings.Contains(err.Error(), "orphan.md") {
			t.Fatalf("err = %v, want orphan.md unlisted", err)
		}
	})
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Every agent reads AGENTS.md before each task. The limit is in docs/README.md.
func TestRulesForAgentsStayShort(t *testing.T) {
	const limit = 1200
	text, err := os.ReadFile("../AGENTS.md")
	if err != nil {
		t.Fatal(err)
	}
	if words := len(strings.Fields(string(text))); words > limit {
		t.Errorf("AGENTS.md has %d words, and %d is the limit: move explanations into docs/architecture", words, limit)
	}
}
