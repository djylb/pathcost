package pathcost_test

import (
	"errors"
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Check library and simulator sources, including tests and platform-specific files.
func TestStdlibOnly(t *testing.T) {
	t.Parallel()

	const module = "github.com/djylb/pathcost"
	allowed := map[string]bool{module: true, module + "/probe": true, module + "/route": true}

	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" {
			return nil
		}
		return checkFileImports(t, path, allowed)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func checkFileImports(t *testing.T, path string, allowed map[string]bool) error {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly|parser.SkipObjectResolution)
	if err != nil {
		return fmt.Errorf("imports in %s: %w", path, err)
	}
	for _, spec := range f.Imports {
		imp, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return fmt.Errorf("imports in %s: %w", path, err)
		}
		if allowed[imp] {
			continue
		}
		if !publicStdlib(imp) {
			t.Errorf("%s imports %s", path, imp)
		} else {
			allowed[imp] = true
		}
	}
	return nil
}

func publicStdlib(imp string) bool {
	if !fs.ValidPath(imp) || strings.Contains(imp, `\`) || strings.HasPrefix(imp, "cmd/") {
		return false
	}
	ctxt := build.Default
	dir := filepath.Join(ctxt.GOROOT, "src")
	dir = installedImportDir(dir, imp)
	if dir == "" {
		return false
	}
	pkg, err := ctxt.ImportDir(dir, 0)
	if _, excluded := errors.AsType[*build.NoGoError](err); excluded {
		ctxt.UseAllFiles = true // a package for another target, such as syscall/js
		pkg, err = ctxt.ImportDir(dir, 0)
	}
	return err == nil && pkg.Goroot && pkg.Name != "main" && len(pkg.GoFiles)+len(pkg.CgoFiles) > 0
}

func installedImportDir(dir, imp string) string {
	for part := range strings.SplitSeq(imp, "/") {
		if part == "internal" || part == "vendor" || part == "testdata" || strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_") {
			return ""
		}
		// Match the installed spelling even on a case-insensitive filesystem.
		entries, err := os.ReadDir(dir)
		if err != nil || !slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == part && e.IsDir() }) {
			return ""
		}
		dir = filepath.Join(dir, part)
	}
	return dir
}

func TestPublicStdlib(t *testing.T) {
	t.Parallel()

	for _, imp := range []string{"fmt", "syscall/js"} {
		if !publicStdlib(imp) {
			t.Errorf("rejected standard library package %q", imp)
		}
	}
	for _, imp := range []string{"cmd/internal/obj", "internal/abi", "net/http/internal", "vendor/net/http", "Fmt", `net\http`, "../fmt"} {
		if publicStdlib(imp) {
			t.Errorf("accepted non-public import %q", imp)
		}
	}
}
