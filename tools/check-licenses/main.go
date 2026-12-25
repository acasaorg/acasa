// Command check-licenses verifies that:
//  1. Every Go module in the root module (read from `go list -m -json all` on
//     stdin or a file) has an OSI-approved license compatible with acasa's
//     AGPL-3.0-or-later license.
//  2. Every Go module in sdk/ (if provided via -sdk-modules) uses a permissive
//     Apache-2.0-compatible license (zero AGPL/GPL/LGPL/SSPL).
//  3. Apache-2.0 boundary paths (sdk/, api/openapi.json, design/tokens.json)
//     contain zero AGPL/GPL license notices.
//  4. Installed web/node_modules packages carry AGPL-3.0-compatible licenses.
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

var (
	permissiveLicenses = map[string]bool{
		"Apache-2.0":    true,
		"MIT":           true,
		"MIT-0":         true,
		"BSD-3-Clause":  true,
		"BSD-2-Clause":  true,
		"0BSD":          true,
		"ISC":           true,
		"MPL-2.0":       true,
		"Unlicense":     true,
		"CC0-1.0":       true,
		"CC-BY-4.0":     true,
		"Zlib":          true,
		"BSL-1.0":       true,
		"OFL-1.1":       true,
		"BlueOak-1.0.0": true,
		"Python-2.0":    true,
		"WTFPL":         true,
		"Artistic-2.0":  true,
		"UPL-1.0":       true,
	}

	rootExtraAllowed = map[string]bool{
		"LGPL-2.1":          true,
		"LGPL-2.1-or-later": true,
		"LGPL-3.0":          true,
		"LGPL-3.0-or-later": true,
		"GPL-3.0":           true,
		"GPL-3.0-or-later":  true,
		"AGPL-3.0":          true,
		"AGPL-3.0-or-later": true,
	}

	spdxCopyleftHeaderRe = regexp.MustCompile(`(?i)(?:SPDX-License-Identifier\s*:\s*[^\n]*(?:AGPL|GPL)|GNU\s+Affero\s+General\s+Public\s+License)`)
	spdxTokenSplitRe     = regexp.MustCompile(`[\s()]+`)
)

func main() {
	root := flag.String("root", ".", "repository root directory")
	rootModsFile := flag.String("go-modules", "", "path to `go list -m -json all` output for root module (or '-' for stdin)")
	sdkModsFile := flag.String("sdk-modules", "", "optional path to `go list -m -json all` output for sdk/ module")
	flag.Parse()

	if err := run(*root, *rootModsFile, *sdkModsFile); err != nil {
		fmt.Fprintf(os.Stderr, "check-licenses: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("check-licenses: all Go, SDK boundary, and web dependency licenses ok")
}

func run(repoRoot, rootModsFile, sdkModsFile string) error {
	var errs []string

	if rootModsFile != "" {
		raw, err := readInputFile(rootModsFile)
		if err != nil {
			errs = append(errs, err.Error())
		} else if err := checkGoModulesJSON(raw, false); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if sdkModsFile != "" {
		raw, err := readInputFile(sdkModsFile)
		if err != nil {
			errs = append(errs, err.Error())
		} else if err := checkGoModulesJSON(raw, true); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if err := checkApacheBoundary(repoRoot); err != nil {
		errs = append(errs, err.Error())
	}
	webNodeModules := filepath.Join(repoRoot, "web", "node_modules")
	if st, err := os.Stat(webNodeModules); err == nil && st.IsDir() {
		if err := checkWebNodeModules(webNodeModules); err != nil {
			errs = append(errs, err.Error())
		}
	}

	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "\n"))
	}
	return nil
}

func readInputFile(path string) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(os.Stdin)
	}
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return r.ReadFile(base)
}

func checkGoModulesJSON(raw []byte, permissiveOnly bool) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var problems []string
	checked := 0
	for {
		var m goModule
		if err := dec.Decode(&m); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fmt.Errorf("decode go list json: %w", err)
		}
		if m.Main || m.Dir == "" {
			continue
		}
		checked++
		lic, err := detectDirLicense(m.Dir)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s@%s: %v", m.Path, m.Version, err))
			continue
		}
		if !isLicenseAllowed(lic, permissiveOnly) {
			scope := "root"
			if permissiveOnly {
				scope = "sdk (Apache-2.0)"
			}
			problems = append(problems, fmt.Sprintf("%s@%s: license %q is not allowed in %s", m.Path, m.Version, lic, scope))
		}
	}
	if checked == 0 {
		return errors.New("no Go modules with local directories were checked")
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

func detectDirLicense(dir string) (string, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return "", fmt.Errorf("open dir: %w", err)
	}
	defer func() { _ = r.Close() }()

	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("read dir: %w", err)
	}
	var candidates []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		upper := strings.ToUpper(e.Name())
		if strings.HasPrefix(upper, "LICENSE") || strings.HasPrefix(upper, "LICENCE") || strings.HasPrefix(upper, "COPYING") {
			candidates = append(candidates, e.Name())
		}
	}
	if len(candidates) == 0 {
		return "", errors.New("no LICENSE or COPYING file found")
	}
	slices.Sort(candidates)

	var combined strings.Builder
	for _, name := range candidates {
		data, err := r.ReadFile(name)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", name, err)
		}
		combined.Write(data)
		combined.WriteByte('\n')
	}
	lic := classifyLicenseText(combined.String())
	if lic == "Unknown" {
		return "", errors.New("could not classify license text")
	}
	return lic, nil
}

// classifyLicenseText identifies standard open-source license texts.
// Rejects SSPL and GPL-2.0-only explicitly before permissive fallbacks.
func classifyLicenseText(text string) string {
	norm := strings.ToLower(strings.Join(strings.Fields(text), " "))

	if strings.Contains(norm, "server side public license") {
		return "SSPL-1.0"
	}
	if strings.Contains(norm, "gnu affero general public license") {
		return "AGPL-3.0"
	}
	if strings.Contains(norm, "gnu lesser general public license") {
		if strings.Contains(norm, "version 3") {
			return "LGPL-3.0"
		}
		return "LGPL-2.1"
	}
	if strings.Contains(norm, "gnu general public license") {
		if strings.Contains(norm, "version 3") {
			return "GPL-3.0"
		}
		return "GPL-2.0-only"
	}
	if strings.Contains(norm, "apache license") && strings.Contains(norm, "version 2.0") {
		return "Apache-2.0"
	}
	if strings.Contains(norm, "mozilla public license") && strings.Contains(norm, "2.0") {
		return "MPL-2.0"
	}
	if strings.Contains(norm, "permission is hereby granted, free of charge, to any person obtaining a copy") {
		return "MIT"
	}
	if strings.Contains(norm, "permission to use, copy, modify, and/or distribute this software for any purpose with or without fee is hereby granted") {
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
	if strings.Contains(norm, "this software is provided 'as-is', without any express or implied warranty") && strings.Contains(norm, "altered source versions must be plainly marked") {
		return "Zlib"
	}
	return "Unknown"
}

func isLicenseAllowed(lic string, permissiveOnly bool) bool {
	if permissiveLicenses[lic] {
		return true
	}
	if !permissiveOnly && rootExtraAllowed[lic] {
		return true
	}
	return false
}

// isSPDXExpressionAllowed evaluates simple SPDX expressions (single IDs, OR, AND).
// For OR, at least one branch must be allowed; for AND, every branch must be allowed.
func isSPDXExpressionAllowed(expr string, permissiveOnly bool) bool {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return false
	}
	for strings.HasPrefix(expr, "(") && strings.HasSuffix(expr, ")") {
		inner := strings.TrimSpace(expr[1 : len(expr)-1])
		if strings.Count(inner, "(") == strings.Count(inner, ")") {
			expr = inner
		} else {
			break
		}
	}
	if parts := strings.Split(expr, " OR "); len(parts) > 1 {
		for _, p := range parts {
			if isSPDXExpressionAllowed(p, permissiveOnly) {
				return true
			}
		}
		return false
	}
	if parts := strings.Split(expr, " AND "); len(parts) > 1 {
		for _, p := range parts {
			if !isSPDXExpressionAllowed(p, permissiveOnly) {
				return false
			}
		}
		return true
	}
	tokens := spdxTokenSplitRe.Split(strings.TrimSpace(expr), -1)
	if len(tokens) == 1 {
		return isLicenseAllowed(tokens[0], permissiveOnly)
	}
	return false
}

func checkApacheBoundary(repoRoot string) error {
	r, err := os.OpenRoot(repoRoot)
	if err != nil {
		return fmt.Errorf("open repo root: %w", err)
	}
	defer func() { _ = r.Close() }()

	relTargets := []string{
		"sdk",
		"api/openapi.json",
		"design/tokens.json",
	}
	var problems []string
	for _, rel := range relTargets {
		st, err := r.Stat(rel)
		if err != nil {
			continue
		}
		if !st.IsDir() {
			if err := scanRootFileForCopyleft(r, rel); err != nil {
				problems = append(problems, err.Error())
			}
			continue
		}
		err = fs.WalkDir(r.FS(), rel, func(path string, d fs.DirEntry, walkErr error) error {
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
	if spdxCopyleftHeaderRe.Match(data) {
		return fmt.Errorf("Apache-2.0 boundary violation: copyleft header found in %s", rel)
	}
	return nil
}

type npmPkg struct {
	Name    string `json:"name"`
	License any    `json:"license"`
}

func checkWebNodeModules(nodeModulesDir string) error {
	entries, err := os.ReadDir(nodeModulesDir)
	if err != nil {
		return fmt.Errorf("read %s: %w", nodeModulesDir, err)
	}
	var pkgDirs []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(nodeModulesDir, name)
		if strings.HasPrefix(name, "@") {
			sub, err := os.ReadDir(full)
			if err != nil {
				continue
			}
			for _, se := range sub {
				pkgDirs = append(pkgDirs, filepath.Join(full, se.Name()))
			}
			continue
		}
		pkgDirs = append(pkgDirs, full)
	}

	var problems []string
	for _, dir := range pkgDirs {
		r, err := os.OpenRoot(dir)
		if err != nil {
			continue
		}
		raw, err := r.ReadFile("package.json")
		_ = r.Close()
		if err != nil {
			continue
		}
		var p npmPkg
		if err := json.Unmarshal(raw, &p); err != nil {
			problems = append(problems, fmt.Sprintf("web/%s: invalid package.json", filepath.Base(dir)))
			continue
		}
		licStr := ""
		switch v := p.License.(type) {
		case string:
			licStr = strings.TrimSpace(v)
		case map[string]any:
			if t, ok := v["type"].(string); ok {
				licStr = strings.TrimSpace(t)
			}
		}
		if licStr != "" && isSPDXExpressionAllowed(licStr, false) {
			continue
		}
		if detected, err := detectDirLicense(dir); err == nil && isLicenseAllowed(detected, false) {
			continue
		}
		problems = append(problems, fmt.Sprintf("web package %q (%s): disallowed or unknown license %q", p.Name, dir, licStr))
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}
