// Package internal has no code of its own. This test enforces the import rule the two-process
// fallback depends on.
package internal

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	wailsModule = "github.com/wailsapp/wails"
	shellImport = "github.com/raorbit/dota-recorder-go/internal/shell"
)

// Only cmd/dotarec and internal/shell may import Wails, and only cmd/dotarec may import the shell.
// If the core kept away from Wails, the window can move into a child process without touching it.
func TestOnlyTheShellImportsWails(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == "shell" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if strings.HasPrefix(imported, wailsModule) || imported == shellImport {
				t.Errorf("%s imports %s; only cmd/dotarec and internal/shell may depend on the desktop layer", path, imported)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
