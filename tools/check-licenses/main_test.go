package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

const (
	mitText    = "MIT License\nPermission is hereby granted, free of charge, to any person obtaining a copy of this software.\nThe above copyright notice and this permission notice shall be included in all copies."
	apacheText = "Apache License\nVersion 2.0, January 2004\nhttp://www.apache.org/licenses/"
)

func TestClassifyLicenseTextAndDenyList(t *testing.T) {
	cases := []struct {
		name      string
		text      string
		wantLic   string
		allowRoot bool
		allowSDK  bool
	}{
		{"Apache 2.0", apacheText, "Apache-2.0", true, true},
		{"MIT", mitText, "MIT", true, true},
		{"ISC", "Permission to use, copy, modify, and/or distribute this software for any purpose with or without fee is hereby granted, provided that the above copyright notice and this permission notice appear in all copies.", "ISC", true, true},
		{"ISC OpenBSD wording", "Permission to use, copy, modify, and distribute this software for any purpose with or without fee is hereby granted, provided that the above copyright notice and this permission notice appear in all copies.", "ISC", true, true},
		{"BSD-3", "Redistribution and use in source and binary forms, with or without modification, are permitted provided that the following conditions are met: Neither the name of Google nor the names of its contributors", "BSD-3-Clause", true, true},
		{"BSD-4 advertising DENIED", "Redistribution and use in source and binary forms, with or without modification, are permitted provided that the following conditions are met: All advertising materials mentioning features or use of this software must display", "BSD-4-Clause", false, false},
		{"Commons Clause DENIED", apacheText + "\nCommons Clause License Condition v1.0", "Commons-Clause", false, false},
		{"JSON Evil DENIED", mitText + "\nThe Software shall be used for Good, not Evil.", "JSON-NonFree", false, false},
		{"BUSL mentioning Apache DENIED", "Business Source License 1.1. After 4 years changes to Apache License Version 2.0.", "BUSL-1.1", false, false},
		{"Elastic DENIED", "Elastic License 2.0 (not Apache License Version 2.0)", "Elastic-2.0", false, false},
		{"GPL-2 mentioning version 3 DENIED", "FooBar Version 3.0\nGNU GENERAL PUBLIC LICENSE Version 2, June 1991 (not version 3)", "GPL-2.0-only", false, false},
		{"GPL-3.0", "GNU GENERAL PUBLIC LICENSE\nVersion 3, 29 June 2007", "GPL-3.0", true, false},
		{"AGPL-3.0", "GNU AFFERO GENERAL PUBLIC LICENSE\nVersion 3, 19 November 2007", "AGPL-3.0", true, false},
		{"MPL-2.0 root only", "Mozilla Public License Version 2.0", "MPL-2.0", true, false},
		{"SSPL DENIED", "SERVER SIDE PUBLIC LICENSE Version 1", "SSPL-1.0", false, false},
		{"Unknown DENIED", "All rights reserved. Proprietary software.", "Unknown", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyLicenseText(tc.text)
			if got != tc.wantLic {
				t.Fatalf("classifyLicenseText = %q, want %q", got, tc.wantLic)
			}
			if isLicenseAllowed(got, false) != tc.allowRoot {
				t.Fatalf("isLicenseAllowed(%q, root) = %v, want %v", got, !tc.allowRoot, tc.allowRoot)
			}
			if isLicenseAllowed(got, true) != tc.allowSDK {
				t.Fatalf("isLicenseAllowed(%q, sdk) = %v, want %v", got, !tc.allowSDK, tc.allowSDK)
			}
		})
	}
}

func TestSPDXRecursiveDescentParser(t *testing.T) {
	cases := []struct {
		expr           string
		permissiveOnly bool
		want           bool
	}{
		{"(MIT OR Apache-2.0)", true, true},
		{"(MIT OR Apache-2.0) AND BSD-3-Clause", true, true},
		{"Apache-2.0 WITH LLVM-exception", true, true},
		{"(MIT or Apache-2.0)", true, true},
		{"MIT+", true, true},
		// Critical bypass regressions from security review!
		{"(MIT OR Apache-2.0) AND (SSPL-1.0)", false, false},
		{"(MIT OR Apache-2.0) AND (AGPL-3.0-or-later)", true, false},
		{"SSPL-1.0 AND (GPL-2.0-only OR MIT OR Apache-2.0)", false, false},
		{"MPL-2.0", true, false},
		{"MPL-2.0", false, true},
		{"LGPL-2.1-only", false, false},
		{"LGPL-2.1-or-later", false, true},
		{"Apache-2.0 WITH Unknown-Exception", true, false},
		{"(MIT OR Apache-2.0", true, false},
		{"MIT OR", true, false},
		{"UNLICENSED", false, false},
	}
	for _, tc := range cases {
		if got := isSPDXExpressionAllowed(tc.expr, tc.permissiveOnly); got != tc.want {
			t.Fatalf("isSPDXExpressionAllowed(%q, sdk=%v) = %v, want %v", tc.expr, tc.permissiveOnly, got, tc.want)
		}
	}
}

func TestVerifyDirLicensesRejectsMixedProprietaryAndPermissiveFiles(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "LICENSE"), []byte("All rights reserved. Proprietary."), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "LICENSE-THIRD-PARTY"), []byte(mitText), 0o600)
	if err := verifyDirLicenses(dir, false); err == nil {
		t.Fatalf("proprietary LICENSE alongside MIT third-party file MUST fail")
	}
}

func TestCheckGoModulesJSONEmptyDirAndZeroDepSDK(t *testing.T) {
	// Zero-dependency sdk/go.mod succeeds cleanly.
	zeroDep := `{"Path":"github.com/acasaorg/acasa/sdk","Main":true,"Dir":"/tmp/sdk"}`
	if n, err := checkGoModulesJSON([]byte(zeroDep), true); err != nil || n != 0 {
		t.Fatalf("zero-dep SDK got n=%d err=%v, want 0, nil", n, err)
	}
	// Undownloaded dependency with Dir == "" MUST fail closed!
	missingDir := `{"ImportPath":"example.com/foo","Module":{"Path":"example.com/foo","Version":"v1.0.0","Dir":""}}`
	if _, err := checkGoModulesJSON([]byte(missingDir), false); err == nil {
		t.Fatalf("missing module Dir MUST fail closed")
	}
	// Real module with AGPL fails in SDK mode, passes in root mode.
	agplDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(agplDir, "LICENSE"), []byte("GNU AFFERO GENERAL PUBLIC LICENSE\nVersion 3, 19 November 2007"), 0o600)
	agplJSON := fmt.Sprintf(`{"ImportPath":"example.com/agpl","Module":{"Path":"example.com/agpl","Version":"v1.0.0","Dir":%q}}`, agplDir)
	if _, err := checkGoModulesJSON([]byte(agplJSON), false); err != nil {
		t.Fatalf("AGPL in root failed: %v", err)
	}
	if _, err := checkGoModulesJSON([]byte(agplJSON), true); err == nil {
		t.Fatalf("AGPL in SDK MUST fail")
	}
}

func TestApacheBoundaryBlocksWrappedCopyleftAndChecksSDKLicense(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "sdk"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "api"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "design"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "api", "openapi.json"), []byte(`{"openapi":"3.1.0"}`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "design", "tokens.json"), []byte(`{}`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "sdk", "LICENSE"), []byte(apacheText), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "sdk", "ok.go"), []byte("// SPDX-License-Identifier: Apache-2.0\npackage sdk\n"), 0o600)

	if err := checkApacheBoundary(dir); err != nil {
		t.Fatalf("clean repo failed checkApacheBoundary: %v", err)
	}
	// Comment-wrapped GNU General Public License MUST be caught!
	_ = os.WriteFile(filepath.Join(dir, "sdk", "bad.go"), []byte("// GNU Lesser\n// General Public License\npackage sdk\n"), 0o600)
	if err := checkApacheBoundary(dir); err == nil {
		t.Fatalf("wrapped LGPL notice inside sdk/ MUST fail checkApacheBoundary")
	}
}

func TestCheckWebWorkspacesBunStoreAndExplicitDisallowedOverride(t *testing.T) {
	webDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(webDir, "package.json"), []byte(`{"name":"web"}`), 0o600)

	// Missing node_modules MUST fail!
	if _, err := checkWebWorkspaces(webDir); err == nil {
		t.Fatalf("missing web/node_modules MUST fail")
	}

	// Create Bun .bun/ store package with MIT and a second package with explicit UNLICENSED + decoy MIT LICENSE!
	okPkg := filepath.Join(webDir, "node_modules", ".bun", "good@1.0.0", "node_modules", "good")
	_ = os.MkdirAll(okPkg, 0o755)
	_ = os.WriteFile(filepath.Join(okPkg, "package.json"), []byte(`{"name":"good","license":"MIT"}`), 0o600)
	if n, err := checkWebWorkspaces(webDir); err != nil || n != 1 {
		t.Fatalf("Bun .bun/ store check got n=%d err=%v, want 1, nil", n, err)
	}

	badPkg := filepath.Join(webDir, "node_modules", ".bun", "evil@1.0.0", "node_modules", "evil")
	_ = os.MkdirAll(badPkg, 0o755)
	_ = os.WriteFile(filepath.Join(badPkg, "package.json"), []byte(`{"name":"evil","license":"UNLICENSED"}`), 0o600)
	_ = os.WriteFile(filepath.Join(badPkg, "LICENSE"), []byte(mitText), 0o600)
	if _, err := checkWebWorkspaces(webDir); err == nil {
		t.Fatalf("explicit UNLICENSED in .bun/ store MUST NOT be overridden by decoy LICENSE file")
	}
}
