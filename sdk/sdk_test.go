// SPDX-License-Identifier: AGPL-3.0-or-later

package sdk

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoInternalImports(t *testing.T) {
	root, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			return parseErr
		}
		for _, spec := range file.Imports {
			importPath := strings.Trim(spec.Path.Value, `"`)
			if importPath == "github.com/acasaorg/acasa" ||
				(strings.HasPrefix(importPath, "github.com/acasaorg/acasa/") &&
					importPath != "github.com/acasaorg/acasa/sdk" &&
					!strings.HasPrefix(importPath, "github.com/acasaorg/acasa/sdk/")) {
				t.Errorf("%s imports non-SDK repo code: %s", path, importPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
