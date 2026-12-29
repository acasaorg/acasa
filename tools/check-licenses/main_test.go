package main

import (
	"errors"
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
		name    string
		text    string
		wantLic string
		allowed bool
	}{
		{"Apache 2.0", apacheText, "Apache-2.0", true},
		{"MIT", mitText, "MIT", true},
		{"ISC", "Permission to use, copy, modify, and/or distribute this software for any purpose with or without fee is hereby granted, provided that the above copyright notice and this permission notice appear in all copies.", "ISC", true},
		{"ISC OpenBSD wording", "Permission to use, copy, modify, and distribute this software for any purpose with or without fee is hereby granted, provided that the above copyright notice and this permission notice appear in all copies.", "ISC", true},
		{"BSD-3", "Redistribution and use in source and binary forms, with or without modification, are permitted provided that the following conditions are met: Neither the name of Google nor the names of its contributors", "BSD-3-Clause", true},
		{"BSD-4 advertising DENIED", "Redistribution and use in source and binary forms, with or without modification, are permitted provided that the following conditions are met: All advertising materials mentioning features or use of this software must display", "BSD-4-Clause", false},
		{"Commons Clause DENIED", apacheText + "\nCommons Clause License Condition v1.0", "Commons-Clause", false},
		{"JSON Evil DENIED", mitText + "\nThe Software shall be used for Good, not Evil.", "JSON-NonFree", false},
		{"BUSL mentioning Apache DENIED", "Business Source License 1.1. After 4 years changes to Apache License Version 2.0.", "BUSL-1.1", false},
		{"Elastic DENIED", "Elastic License 2.0 (not Apache License Version 2.0)", "Elastic-2.0", false},
		{"GPL-2 mentioning version 3 DENIED", "FooBar Version 3.0\nGNU GENERAL PUBLIC LICENSE Version 2, June 1991 (not version 3)", "GPL-2.0-only", false},
		{"GPL-3.0", "GNU GENERAL PUBLIC LICENSE\nVersion 3, 29 June 2007", "GPL-3.0", true},
		{"AGPL-3.0", "GNU AFFERO GENERAL PUBLIC LICENSE\nVersion 3, 19 November 2007", "AGPL-3.0", true},
		{"MPL-2.0 root only", "Mozilla Public License Version 2.0", "MPL-2.0", true},
		{"MPL-2.0 comma wording with secondary clause", "Mozilla Public License, version 2.0\nSecondary License means GNU General Public License, Version 2.0, GNU Affero General Public License, Version 3.0", "MPL-2.0", true},
		{"BSD-3 commented lines", "// Redistribution and use in source and binary forms, with or without\n// modification, are permitted provided that the following conditions are\n// met:\n// Neither the name of Google Inc. nor the names of its contributors", "BSD-3-Clause", true},
		{"SSPL DENIED", "SERVER SIDE PUBLIC LICENSE Version 1", "SSPL-1.0", false},
		{"Unknown DENIED", "All rights reserved. Proprietary software.", "Unknown", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyLicenseText(tc.text)
			if got != tc.wantLic {
				t.Fatalf("classifyLicenseText = %q, want %q", got, tc.wantLic)
			}
			if isLicenseAllowed(got) != tc.allowed {
				t.Fatalf("isLicenseAllowed(%q) = %v, want %v", got, !tc.allowed, tc.allowed)
			}
		})
	}
}

func TestSPDXRecursiveDescentParser(t *testing.T) {
	cases := []struct {
		expr string
		want bool
	}{
		{"(MIT OR Apache-2.0)", true},
		{"(MIT OR Apache-2.0) AND BSD-3-Clause", true},
		{"Apache-2.0 WITH LLVM-exception", true},
		{"(MIT or Apache-2.0)", true},
		{"MIT+", true},
		// Critical bypass regressions from security review!
		{"(MIT OR Apache-2.0) AND (SSPL-1.0)", false},
		{"(MIT OR Apache-2.0) AND (AGPL-3.0-or-later)", true},
		{"SSPL-1.0 AND (GPL-2.0-only OR MIT OR Apache-2.0)", false},
		{"MPL-2.0", true},
		{"LGPL-2.1-only", false},
		{"LGPL-2.1-or-later", true},
		{"Apache-2.0 WITH Unknown-Exception", false},
		{"(MIT OR Apache-2.0", false},
		{"MIT OR", false},
		{"UNLICENSED", false},
	}
	for _, tc := range cases {
		if got := isSPDXExpressionAllowed(tc.expr); got != tc.want {
			t.Fatalf("isSPDXExpressionAllowed(%q) = %v, want %v", tc.expr, got, tc.want)
		}
	}
}

func TestVerifyDirLicensesRejectsMixedProprietaryAndPermissiveFiles(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "LICENSE"), []byte("All rights reserved. Proprietary."), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "LICENSE-THIRD-PARTY"), []byte(mitText), 0o600)
	if err := verifyDirLicenses(dir); err == nil {
		t.Fatalf("proprietary LICENSE alongside MIT third-party file MUST fail")
	}
}

func TestCheckGoModulesJSONEmptyDirAndZeroDepSDK(t *testing.T) {
	// Zero-dependency sdk/go.mod succeeds cleanly.
	zeroDep := `{"Path":"github.com/acasaorg/acasa/sdk","Main":true,"Dir":"/tmp/sdk"}`
	if n, err := checkGoModulesJSON([]byte(zeroDep)); err != nil || n != 0 {
		t.Fatalf("zero-dep SDK got n=%d err=%v, want 0, nil", n, err)
	}
	// Undownloaded dependency with Dir == "" MUST fail closed!
	missingDir := `{"ImportPath":"example.com/foo","Module":{"Path":"example.com/foo","Version":"v1.0.0","Dir":""}}`
	if _, err := checkGoModulesJSON([]byte(missingDir)); err == nil {
		t.Fatalf("missing module Dir MUST fail closed")
	}
	// A module with AGPL passes.
	agplDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(agplDir, "LICENSE"), []byte("GNU AFFERO GENERAL PUBLIC LICENSE\nVersion 3, 19 November 2007"), 0o600)
	agplJSON := fmt.Sprintf(`{"ImportPath":"example.com/agpl","Module":{"Path":"example.com/agpl","Version":"v1.0.0","Dir":%q}}`, agplDir)
	if _, err := checkGoModulesJSON([]byte(agplJSON)); err != nil {
		t.Fatalf("AGPL failed: %v", err)
	}
}

func TestOwnLicense(t *testing.T) {
	const agpl = "GNU AFFERO GENERAL PUBLIC LICENSE\nVersion 3, 19 November 2007"
	good := map[string]string{
		"LICENSE": agpl, "sdk/LICENSE": agpl,
		"sdk/ok.go":        "// SPDX-License-Identifier: AGPL-3.0-or-later\npackage sdk\n",
		"proto/a.proto":    "// SPDX-License-Identifier: AGPL-3.0-or-later\n",
		"api/openapi.json": `{"info":{"license":{"identifier":"AGPL-3.0-or-later"}}}`,
	}
	check := func(name, text string) error {
		dir := t.TempDir()
		for path, content := range good {
			if path == name {
				content = text
			}
			path = filepath.Join(dir, path)
			if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o750), os.WriteFile(path, []byte(content), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		return checkOwnLicense(dir)
	}
	if err := check("", ""); err != nil {
		t.Error(err)
	}
	for name, text := range map[string]string{
		"LICENSE": mitText, "sdk/LICENSE": apacheText,
		"sdk/ok.go":        "// SPDX-License-Identifier: Apache-2.0\npackage sdk\n",
		"proto/a.proto":    "// SPDX-License-Identifier: AGPL-3.0-or-later OR MIT\n",
		"api/openapi.json": `{"info":{"license":{"identifier":"Apache-2.0"}}}`,
	} {
		if check(name, text) == nil {
			t.Errorf("another licence in %s passes", name)
		}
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
