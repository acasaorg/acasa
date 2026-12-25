package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClassifyLicenseTextAndPolicy(t *testing.T) {
	cases := []struct {
		name      string
		text      string
		wantLic   string
		allowRoot bool
		allowSDK  bool
	}{
		{"Apache 2.0", "Apache License\nVersion 2.0, January 2004", "Apache-2.0", true, true},
		{"MIT", "Permission is hereby granted, free of charge, to any person obtaining a copy of this software", "MIT", true, true},
		{"BSD-3", "Redistribution and use in source and binary forms, with or without modification, are permitted provided that the following conditions are met: Neither the name of Google nor the names of its contributors", "BSD-3-Clause", true, true},
		{"BSD-2", "Redistribution and use in source and binary forms, with or without modification, are permitted provided that the following conditions are met: 1. Source 2. Binary", "BSD-2-Clause", true, true},
		{"ISC", "Permission to use, copy, modify, and/or distribute this software for any purpose with or without fee is hereby granted", "ISC", true, true},
		{"AGPL-3.0", "GNU AFFERO GENERAL PUBLIC LICENSE Version 3, 19 November 2007", "AGPL-3.0", true, false},
		{"GPL-2.0-only", "GNU GENERAL PUBLIC LICENSE Version 2, June 1991", "GPL-2.0-only", false, false},
		{"SSPL", "SERVER SIDE PUBLIC LICENSE Version 1", "SSPL-1.0", false, false},
		{"Unknown", "All rights reserved. Proprietary software.", "Unknown", false, false},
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

func TestSPDXExpressionEvaluation(t *testing.T) {
	if !isSPDXExpressionAllowed("(MIT OR Apache-2.0)", true) {
		t.Fatalf("expected (MIT OR Apache-2.0) allowed in SDK")
	}
	if !isSPDXExpressionAllowed("(MIT OR GPL-2.0-only)", false) {
		t.Fatalf("expected (MIT OR GPL-2.0-only) allowed via MIT branch")
	}
	if isSPDXExpressionAllowed("(MIT AND SSPL-1.0)", false) {
		t.Fatalf("expected (MIT AND SSPL-1.0) rejected")
	}
	if isSPDXExpressionAllowed("AGPL-3.0-or-later", true) {
		t.Fatalf("expected AGPL-3.0-or-later rejected in SDK")
	}
	if isSPDXExpressionAllowed("UNLICENSED", false) {
		t.Fatalf("expected UNLICENSED rejected")
	}
}

func TestApacheBoundaryBlocksAGPLHeaders(t *testing.T) {
	dir := t.TempDir()
	sdkDir := filepath.Join(dir, "sdk")
	if err := os.MkdirAll(sdkDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	cleanFile := filepath.Join(sdkDir, "ok.go")
	if err := os.WriteFile(cleanFile, []byte("// SPDX-License-Identifier: Apache-2.0\npackage sdk\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := checkApacheBoundary(dir); err != nil {
		t.Fatalf("clean sdk failed checkApacheBoundary: %v", err)
	}

	badFile := filepath.Join(sdkDir, "leaked.go")
	if err := os.WriteFile(badFile, []byte("// SPDX-License-Identifier: AGPL-3.0-or-later\npackage sdk\n"), 0o600); err != nil {
		t.Fatalf("WriteFile bad: %v", err)
	}
	if err := checkApacheBoundary(dir); err == nil {
		t.Fatalf("AGPL file inside sdk/ MUST fail checkApacheBoundary")
	}
}
