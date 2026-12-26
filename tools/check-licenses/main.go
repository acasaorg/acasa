// Command check-licenses verifies that:
//  1. Every actually-imported Go dependency in acasa's root and provider modules
//     carries an OSI-approved license compatible with AGPL-3.0-or-later.
//  2. Every Go dependency in sdk/ carries a strictly permissive Apache-2.0-
//     compatible license (zero AGPL/GPL/LGPL/MPL/SSPL/BUSL).
//  3. Apache-2.0 boundary paths (sdk/, api/openapi.json, design/tokens.json)
//     contain zero copyleft/proprietary notices and sdk/LICENSE is Apache-2.0.
//  4. Every installed web package (including Bun's .bun/ store, nested
//     node_modules, and workspace packages) carries an AGPL-3.0-compatible
//     license without allowing file fallbacks to override explicit disallowed
//     package.json declarations.
//
// See docs/architecture/pull-requests.md and docs/architecture/reused-code.md.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type goModule struct {
	Path     string `json:"Path"`
	Version  string `json:"Version"`
	Main     bool   `json:"Main"`
	Indirect bool   `json:"Indirect"`
	Dir      string `json:"Dir"`
}

// goListItem decodes either a `go list -deps -test -json ./...` Package object
// (with nested Module) or a `go list -m -json all` Module object.
type goListItem struct {
	Path    string    `json:"Path"`
	Version string    `json:"Version"`
	Main    bool      `json:"Main"`
	Dir     string    `json:"Dir"`
	Module  *goModule `json:"Module"`
}

var (
	// Strictly permissive licenses allowed in Apache-2.0 sdk/ modules.
	permissiveLicenses = map[string]bool{
		"Apache-2.0":    true,
		"MIT":           true,
		"MIT-0":         true,
		"BSD-3-Clause":  true,
		"BSD-2-Clause":  true,
		"0BSD":          true,
		"ISC":           true,
		"Unlicense":     true,
		"CC0-1.0":       true,
		"Zlib":          true,
		"BSL-1.0":       true,
		"BlueOak-1.0.0": true,
		"Python-2.0":    true,
		"WTFPL":         true,
		"Artistic-2.0":  true,
		"UPL-1.0":       true,
	}

	// Additional licenses allowed in root AGPL-3.0-or-later and web packages
	// (never in Apache-2.0 sdk/). Note LGPL-2.1-only is excluded because FSF
	// treats it as incompatible with GPLv3/AGPLv3.
	rootExtraAllowed = map[string]bool{
		"MPL-2.0":           true,
		"CC-BY-4.0":         true,
		"OFL-1.1":           true,
		"LGPL-2.1-or-later": true,
		"LGPL-3.0":          true,
		"LGPL-3.0-only":     true,
		"LGPL-3.0-or-later": true,
		"GPL-3.0":           true,
		"GPL-3.0-only":      true,
		"GPL-3.0-or-later":  true,
		"AGPL-3.0":          true,
		"AGPL-3.0-only":     true,
		"AGPL-3.0-or-later": true,
	}

	// Standard OSI-compatible SPDX WITH exceptions.
	allowedSPDXExceptions = map[string]bool{
		"LLVM-exception":          true,
		"GCC-exception-3.1":       true,
		"Classpath-exception-2.0": true,
		"Bison-exception-2.2":     true,
		"Font-exception-2.0":      true,
		"Swift-exception":         true,
	}

	copyleftBoundaryRe = regexp.MustCompile(
		`(?i)(?:SPDX-License-Identifier\s*:\s*[^\n]*(?:AGPL|GPL|LGPL|SSPL|BUSL|Elastic|MPL)|` +
			`GNU\s+(?:Affero\s+|Lesser\s+|Library\s+)?General\s+Public\s+License|` +
			`Server\s+Side\s+Public\s+License|` +
			`Business\s+Source\s+License)`,
	)
	commentPrefixRe = regexp.MustCompile(`(?m)^[ \t]*(?://|/\*|\*+|#)[ \t]*`)
)

func main() {
	root := flag.String("root", ".", "repository root directory")
	rootModsFiles := flag.String("go-modules", "", "comma-separated paths to `go list -deps -test -json ./...` output for root/provider modules (or '-' for stdin)")
	sdkModsFiles := flag.String("sdk-modules", "", "comma-separated paths to `go list -deps -test -json ./...` output for Apache-2.0 sdk modules")
	flag.Parse()

	if strings.TrimSpace(*rootModsFiles) == "" {
		fmt.Fprintln(os.Stderr, "check-licenses: -go-modules is required")
		os.Exit(2)
	}

	summary, err := run(*root, splitCSV(*rootModsFiles), splitCSV(*sdkModsFiles))
	if err != nil {
		fmt.Fprintf(os.Stderr, "check-licenses: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("check-licenses: ok (%s)\n", summary)
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func run(repoRoot string, rootModFiles, sdkModFiles []string) (string, error) {
	var errs []string
	rootChecked := 0
	sdkChecked := 0
	webChecked := 0

	for _, f := range rootModFiles {
		raw, err := readInputFile(f)
		if err != nil {
			errs = append(errs, fmt.Sprintf("read %s: %v", f, err))
			continue
		}
		n, err := checkGoModulesJSON(raw, false)
		rootChecked += n
		if err != nil {
			errs = append(errs, err.Error())
		}
	}
	for _, f := range sdkModFiles {
		raw, err := readInputFile(f)
		if err != nil {
			errs = append(errs, fmt.Sprintf("read %s: %v", f, err))
			continue
		}
		n, err := checkGoModulesJSON(raw, true)
		sdkChecked += n
		if err != nil {
			errs = append(errs, err.Error())
		}
	}

	if err := checkApacheBoundary(repoRoot); err != nil {
		errs = append(errs, err.Error())
	}

	webPkgJSON := filepath.Join(repoRoot, "web", "package.json")
	if _, err := os.Stat(webPkgJSON); err == nil {
		n, err := checkWebWorkspaces(filepath.Join(repoRoot, "web"))
		webChecked = n
		if err != nil {
			errs = append(errs, err.Error())
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, fmt.Sprintf("stat web/package.json: %v", err))
	}

	if len(errs) > 0 {
		return "", errors.New(strings.Join(errs, "\n"))
	}
	return fmt.Sprintf("go-root=%d go-sdk=%d web=%d", rootChecked, sdkChecked, webChecked), nil
}

func readInputFile(path string) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(os.Stdin)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return r.ReadFile(filepath.Base(resolved))
}

func checkGoModulesJSON(raw []byte, permissiveOnly bool) (int, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	seen := make(map[string]goModule)
	decoded := 0
	for {
		var item goListItem
		if err := dec.Decode(&item); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return 0, fmt.Errorf("decode go list json: %w", err)
		}
		decoded++
		var mod *goModule
		if item.Module != nil {
			mod = item.Module
		} else if item.Path != "" {
			mod = &goModule{
				Path:    item.Path,
				Version: item.Version,
				Main:    item.Main,
				Dir:     item.Dir,
			}
		}
		if mod == nil || mod.Main {
			continue
		}
		key := mod.Path + "@" + mod.Version
		if prev, ok := seen[key]; !ok || (prev.Dir == "" && mod.Dir != "") {
			seen[key] = *mod
		}
	}
	if decoded == 0 {
		return 0, errors.New("empty go list JSON input")
	}

	var problems []string
	checked := 0
	for _, m := range seen {
		if m.Dir == "" {
			problems = append(problems, fmt.Sprintf("%s@%s: module directory missing (not downloaded)", m.Path, m.Version))
			continue
		}
		checked++
		if err := verifyDirLicenses(m.Dir, permissiveOnly); err != nil {
			problems = append(problems, fmt.Sprintf("%s@%s: %v", m.Path, m.Version, err))
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return checked, errors.New(strings.Join(problems, "\n"))
	}
	return checked, nil
}

// verifyDirLicenses inspects every LICENSE*/LICENCE*/COPYING*/UNLICENSE* file
// in dir individually (never concatenating unrelated files) and requires every
// recognized license file to be allowed for the given scope.
func verifyDirLicenses(dir string, permissiveOnly bool) error {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open dir: %w", err)
	}
	defer func() { _ = r.Close() }()

	entries, err := fs.ReadDir(r.FS(), ".")
	if err != nil {
		return fmt.Errorf("read dir: %w", err)
	}
	var candidates []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if isPrimaryLicenseFile(e.Name()) {
			candidates = append(candidates, e.Name())
		}
	}
	if len(candidates) == 0 {
		return errors.New("no LICENSE, COPYING, or UNLICENSE file found")
	}
	slices.Sort(candidates)

	for _, name := range candidates {
		data, err := r.ReadFile(name)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		lic := classifyLicenseText(string(data))
		if lic == "Unknown" {
			return fmt.Errorf("%s: could not classify license text", name)
		}
		if !isLicenseAllowed(lic, permissiveOnly) {
			scope := "root"
			if permissiveOnly {
				scope = "sdk (Apache-2.0)"
			}
			return fmt.Errorf("%s: license %q is not allowed in %s", name, lic, scope)
		}
	}
	return nil
}

// isPrimaryLicenseFile matches primary package license files (ignoring
// auxiliary notice catalogs such as LICENSE-3RD-PARTY.md or LICENSE-LOGO).
func isPrimaryLicenseFile(name string) bool {
	upper := strings.ToUpper(name)
	for _, ext := range []string{".MD", ".TXT", ".RST"} {
		upper = strings.TrimSuffix(upper, ext)
	}
	switch upper {
	case "LICENSE", "LICENCE", "COPYING", "UNLICENSE",
		"LICENSE-MIT", "LICENSE-APACHE", "LICENSE-APACHE-2.0", "LICENSE-BSD",
		"LICENSE-ISC", "LICENSE-MPL", "LICENSE-GPL", "LICENSE-LGPL", "LICENSE-AGPL":
		return true
	}
	return false
}

// classifyLicenseText identifies standard open-source license texts and
// explicitly denies non-OSI, proprietary, and AGPL-3.0-incompatible clauses
// BEFORE checking any permissive templates.
func classifyLicenseText(text string) string {
	norm := strings.ToLower(strings.Join(strings.Fields(text), " "))

	// Explicit deny-list of non-OSI / incompatible clauses checked FIRST!
	switch {
	case strings.Contains(norm, "server side public license"):
		return "SSPL-1.0"
	case strings.Contains(norm, "business source license"):
		return "BUSL-1.1"
	case strings.Contains(norm, "elastic license"):
		return "Elastic-2.0"
	case strings.Contains(norm, "commons clause"):
		return "Commons-Clause"
	case strings.Contains(norm, "functional source license"):
		return "FSL-1.1"
	case strings.Contains(norm, "polyform"):
		return "PolyForm"
	case strings.Contains(norm, "used for good, not evil"):
		return "JSON-NonFree"
	case strings.Contains(norm, "creative commons attribution-noncommercial"):
		return "CC-BY-NC"
	case strings.Contains(norm, "all advertising materials mentioning features or use of this software"):
		return "BSD-4-Clause"
	}

	// Copyleft licenses matched by full version headers (never loose "version 3" anywhere!).
	if strings.Contains(norm, "gnu affero general public license") {
		if strings.Contains(norm, "version 3, 19 november 2007") || strings.Contains(norm, "gnu affero general public license version 3") {
			return "AGPL-3.0"
		}
		return "Unknown"
	}
	if strings.Contains(norm, "gnu lesser general public license") {
		if strings.Contains(norm, "version 3, 29 june 2007") || strings.Contains(norm, "gnu lesser general public license version 3") {
			return "LGPL-3.0"
		}
		if strings.Contains(norm, "version 2.1, february 1999") || strings.Contains(norm, "version 2.1 of the license") {
			if strings.Contains(norm, "any later version") {
				return "LGPL-2.1-or-later"
			}
			return "LGPL-2.1-only"
		}
		return "Unknown"
	}
	if strings.Contains(norm, "gnu general public license") {
		if strings.Contains(norm, "version 3, 29 june 2007") || strings.Contains(norm, "gnu general public license version 3") {
			return "GPL-3.0"
		}
		return "GPL-2.0-only"
	}

	// Permissive and weak-copyleft licenses matched by full standard clauses.
	if strings.Contains(norm, "apache license version 2.0, january 2004") ||
		(strings.Contains(norm, "licensed under the apache license, version 2.0") && strings.Contains(norm, "http://www.apache.org/licenses/license-2.0")) {
		return "Apache-2.0"
	}
	if strings.Contains(norm, "mozilla public license version 2.0") {
		return "MPL-2.0"
	}
	if strings.Contains(norm, "permission is hereby granted, free of charge, to any person obtaining a copy") &&
		strings.Contains(norm, "the above copyright notice and this permission notice shall be included") {
		return "MIT"
	}
	if strings.Contains(norm, "permission to use, copy, modify, and/or distribute this software for any purpose with or without fee is hereby granted") ||
		(strings.Contains(norm, "permission to use, copy, modify, and distribute this software for any purpose with or without fee is hereby granted") &&
			strings.Contains(norm, "provided that the above copyright notice and this permission notice appear in all copies")) {
		return "ISC"
	}
	if strings.Contains(norm, "redistribution and use in source and binary forms, with or without modification, are permitted provided that the following conditions are met") {
		if strings.Contains(norm, "neither the name of") || strings.Contains(norm, "nor the names of its contributors") {
			return "BSD-3-Clause"
		}
		return "BSD-2-Clause"
	}
	if strings.Contains(norm, "this is free and unencumbered software released into the public domain") {
		return "Unlicense"
	}
	if strings.Contains(norm, "cc0 1.0 universal") || strings.Contains(norm, "creative commons zero") {
		return "CC0-1.0"
	}
	if strings.Contains(norm, "sil open font license") {
		return "OFL-1.1"
	}
	if strings.Contains(norm, "boost software license") {
		return "BSL-1.0"
	}
	if strings.Contains(norm, "this software is provided 'as-is', without any express or implied warranty") &&
		strings.Contains(norm, "altered source versions must be plainly marked") {
		return "Zlib"
	}
	return "Unknown"
}

func isLicenseAllowed(lic string, permissiveOnly bool) bool {
	// Normalize deprecated '+' suffix (e.g. "Apache-2.0+", "MIT+").
	if strings.HasSuffix(lic, "+") {
		base := strings.TrimSuffix(lic, "+")
		if permissiveLicenses[base] {
			return true
		}
		if !permissiveOnly {
			if base == "GPL-3.0" || base == "AGPL-3.0" || base == "LGPL-2.1" || base == "LGPL-3.0" {
				return true
			}
		}
		return false
	}
	if permissiveLicenses[lic] {
		return true
	}
	if !permissiveOnly && rootExtraAllowed[lic] {
		return true
	}
	return false
}

// ---- Recursive-Descent SPDX Expression Parser (WITH > AND > OR) ----

type spdxParser struct {
	tokens         []string
	pos            int
	permissiveOnly bool
}

// isSPDXExpressionAllowed parses and evaluates an SPDX license expression with
// proper operator precedence (WITH > AND > OR) and balanced parentheses.
func isSPDXExpressionAllowed(expr string, permissiveOnly bool) bool {
	toks := tokenizeSPDX(expr)
	if len(toks) == 0 {
		return false
	}
	p := &spdxParser{tokens: toks, permissiveOnly: permissiveOnly}
	val, ok := p.parseOr()
	if !ok || p.pos != len(p.tokens) {
		return false
	}
	return val
}

func tokenizeSPDX(expr string) []string {
	var toks []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			toks = append(toks, cur.String())
			cur.Reset()
		}
	}
	for _, r := range expr {
		switch r {
		case '(', ')':
			flush()
			toks = append(toks, string(r))
		case ' ', '\t', '\n', '\r':
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return toks
}

func (p *spdxParser) peek() string {
	if p.pos >= len(p.tokens) {
		return ""
	}
	return p.tokens[p.pos]
}

func (p *spdxParser) parseOr() (bool, bool) {
	left, ok := p.parseAnd()
	if !ok {
		return false, false
	}
	for strings.EqualFold(p.peek(), "OR") {
		p.pos++
		right, ok := p.parseAnd()
		if !ok {
			return false, false
		}
		left = left || right
	}
	return left, true
}

func (p *spdxParser) parseAnd() (bool, bool) {
	left, ok := p.parseAtom()
	if !ok {
		return false, false
	}
	for strings.EqualFold(p.peek(), "AND") {
		p.pos++
		right, ok := p.parseAtom()
		if !ok {
			return false, false
		}
		left = left && right
	}
	return left, true
}

func (p *spdxParser) parseAtom() (bool, bool) {
	tok := p.peek()
	if tok == "" || tok == ")" || strings.EqualFold(tok, "OR") || strings.EqualFold(tok, "AND") || strings.EqualFold(tok, "WITH") {
		return false, false
	}
	if tok == "(" {
		p.pos++
		val, ok := p.parseOr()
		if !ok || p.peek() != ")" {
			return false, false
		}
		p.pos++
		return val, true
	}
	p.pos++
	allowed := isLicenseAllowed(tok, p.permissiveOnly)
	if strings.EqualFold(p.peek(), "WITH") {
		p.pos++
		exc := p.peek()
		if exc == "" || exc == "(" || exc == ")" || strings.EqualFold(exc, "OR") || strings.EqualFold(exc, "AND") || strings.EqualFold(exc, "WITH") {
			return false, false
		}
		p.pos++
		allowed = allowed && allowedSPDXExceptions[exc]
	}
	return allowed, true
}

// ---- Apache-2.0 Boundary Guard ----

func checkApacheBoundary(repoRoot string) error {
	r, err := os.OpenRoot(repoRoot)
	if err != nil {
		return fmt.Errorf("open repo root: %w", err)
	}
	defer func() { _ = r.Close() }()

	var problems []string
	// api/openapi.json and design/tokens.json MUST exist and be copyleft-free.
	for _, reqFile := range []string{"api/openapi.json", "design/tokens.json"} {
		if err := scanRootFileForCopyleft(r, reqFile); err != nil {
			problems = append(problems, err.Error())
		}
	}

	// If sdk/ exists, sdk/LICENSE MUST be Apache-2.0 and all files under sdk/ copyleft-free.
	if st, err := r.Stat("sdk"); err == nil && st.IsDir() {
		licBytes, err := r.ReadFile("sdk/LICENSE")
		if err != nil {
			problems = append(problems, fmt.Sprintf("sdk/LICENSE missing or unreadable: %v", err))
		} else if got := classifyLicenseText(string(licBytes)); got != "Apache-2.0" {
			problems = append(problems, fmt.Sprintf("sdk/LICENSE classified as %q, want Apache-2.0", got))
		}
		err = fs.WalkDir(r.FS(), "sdk", func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			if err := scanRootFileForCopyleft(r, path); err != nil {
				problems = append(problems, err.Error())
			}
			return nil
		})
		if err != nil {
			problems = append(problems, err.Error())
		}
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		problems = append(problems, fmt.Sprintf("stat sdk: %v", err))
	}

	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

func scanRootFileForCopyleft(r *os.Root, rel string) error {
	data, err := r.ReadFile(rel)
	if err != nil {
		return fmt.Errorf("read %s: %w", rel, err)
	}
	// Strip line-comment prefixes and collapse single newlines so wrapped
	// copyleft headers like "// GNU Affero\n// General Public License" match.
	unwrapped := commentPrefixRe.ReplaceAllString(string(data), "")
	if copyleftBoundaryRe.MatchString(unwrapped) {
		return fmt.Errorf("Apache-2.0 boundary violation: copyleft/non-permissive notice found in %s", rel)
	}
	return nil
}

// ---- Web node_modules (including Bun .bun/ store, nested node_modules & workspaces) ----

type npmPkg struct {
	Name     string `json:"name"`
	License  any    `json:"license"`
	Licenses []struct {
		Type string `json:"type"`
	} `json:"licenses"`
}

func checkWebWorkspaces(webDir string) (int, error) {
	topNM := filepath.Join(webDir, "node_modules")
	st, err := os.Stat(topNM)
	if err != nil {
		return 0, fmt.Errorf("web/node_modules missing (run bun install): %w", err)
	}
	if !st.IsDir() {
		return 0, errors.New("web/node_modules is not a directory")
	}

	var nmRoots []string
	nmRoots = append(nmRoots, topNM)
	// Also inspect workspace node_modules (e.g. web/client-generator/node_modules).
	entries, err := os.ReadDir(webDir)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", webDir, err)
	}
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "node_modules" || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		subNM := filepath.Join(webDir, e.Name(), "node_modules")
		if st, err := os.Stat(subNM); err == nil && st.IsDir() {
			nmRoots = append(nmRoots, subNM)
		}
	}

	visitedRealDirs := make(map[string]bool)
	var problems []string
	checked := 0

	var walkNodeModules func(nmDir string)
	walkNodeModules = func(nmDir string) {
		ents, err := os.ReadDir(nmDir)
		if err != nil {
			problems = append(problems, fmt.Sprintf("read %s: %v", nmDir, err))
			return
		}
		for _, e := range ents {
			name := e.Name()
			full := filepath.Join(nmDir, name)
			if name == ".bun" {
				bunEntries, err := os.ReadDir(full)
				if err != nil {
					problems = append(problems, fmt.Sprintf("read %s: %v", full, err))
					continue
				}
				for _, be := range bunEntries {
					if !be.IsDir() {
						continue
					}
					subNM := filepath.Join(full, be.Name(), "node_modules")
					if st, err := os.Stat(subNM); err == nil && st.IsDir() {
						walkNodeModules(subNM)
					}
				}
				continue
			}
			if strings.HasPrefix(name, ".") {
				continue
			}
			if strings.HasPrefix(name, "@") {
				scoped, err := os.ReadDir(full)
				if err != nil {
					problems = append(problems, fmt.Sprintf("read %s: %v", full, err))
					continue
				}
				for _, se := range scoped {
					inspectNPMPackageDir(filepath.Join(full, se.Name()), visitedRealDirs, &checked, &problems, walkNodeModules)
				}
				continue
			}
			inspectNPMPackageDir(full, visitedRealDirs, &checked, &problems, walkNodeModules)
		}
	}

	for _, rootNM := range nmRoots {
		walkNodeModules(rootNM)
	}

	if checked == 0 {
		return 0, errors.New("web/node_modules checked 0 packages")
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return checked, errors.New(strings.Join(problems, "\n"))
	}
	return checked, nil
}

func inspectNPMPackageDir(dir string, visited map[string]bool, checked *int, problems *[]string, walkNM func(string)) {
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		*problems = append(*problems, fmt.Sprintf("resolve %s: %v", dir, err))
		return
	}
	st, err := os.Stat(realDir)
	if err != nil {
		*problems = append(*problems, fmt.Sprintf("stat %s: %v", realDir, err))
		return
	}
	if !st.IsDir() || visited[realDir] {
		return
	}
	visited[realDir] = true

	r, err := os.OpenRoot(realDir)
	if err != nil {
		*problems = append(*problems, fmt.Sprintf("open %s: %v", realDir, err))
		return
	}
	raw, err := r.ReadFile("package.json")
	if err != nil {
		_ = r.Close()
		*problems = append(*problems, fmt.Sprintf("%s: missing or unreadable package.json: %v", realDir, err))
		return
	}

	var p npmPkg
	if err := json.Unmarshal(raw, &p); err != nil {
		_ = r.Close()
		*problems = append(*problems, fmt.Sprintf("%s: invalid package.json: %v", realDir, err))
		return
	}
	*checked++

	licExpr := extractNPMLicenseExpr(p)
	if licExpr != "" {
		if refFile, isSee := strings.CutPrefix(strings.ToUpper(licExpr), "SEE LICENSE IN "); isSee {
			origFile := strings.TrimSpace(licExpr[len(licExpr)-len(refFile):])
			data, err := r.ReadFile(origFile)
			_ = r.Close()
			if err != nil {
				*problems = append(*problems, fmt.Sprintf("web package %q: unreadable %s: %v", p.Name, origFile, err))
			} else if lic := classifyLicenseText(string(data)); !isLicenseAllowed(lic, false) {
				*problems = append(*problems, fmt.Sprintf("web package %q: %s classified as %q (disallowed)", p.Name, origFile, lic))
			}
		} else {
			_ = r.Close()
			if !isSPDXExpressionAllowed(licExpr, false) {
				*problems = append(*problems, fmt.Sprintf("web package %q: disallowed license %q", p.Name, licExpr))
			}
		}
	} else {
		_ = r.Close()
		if err := verifyDirLicenses(realDir, false); err != nil {
			*problems = append(*problems, fmt.Sprintf("web package %q: missing license field and %v", p.Name, err))
		}
	}

	nestedNM := filepath.Join(realDir, "node_modules")
	if st, err := os.Stat(nestedNM); err == nil && st.IsDir() {
		walkNM(nestedNM)
	}
}

func extractNPMLicenseExpr(p npmPkg) string {
	switch v := p.License.(type) {
	case string:
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	case map[string]any:
		if t, ok := v["type"].(string); ok && strings.TrimSpace(t) != "" {
			return strings.TrimSpace(t)
		}
	}
	if len(p.Licenses) > 0 {
		var parts []string
		for _, item := range p.Licenses {
			if t := strings.TrimSpace(item.Type); t != "" {
				parts = append(parts, t)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " OR ")
		}
	}
	return ""
}
