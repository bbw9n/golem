package semantic

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// StandardImportPaths returns importable packages from GOROOT/src. This is the
// first lightweight import-path index; module-cache indexing can layer on later.
func StandardImportPaths(ctx context.Context) ([]string, error) {
	root := filepath.Join(runtime.GOROOT(), "src")
	var paths []string
	seen := make(map[string]bool)
	err := filepath.WalkDir(root, func(filename string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if filename == root {
			return nil
		}
		if entry.IsDir() {
			name := entry.Name()
			if name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Name() == "doc.go" || strings.HasSuffix(entry.Name(), ".go") {
			dir := filepath.Dir(filename)
			if seen[dir] {
				return nil
			}
			if hasPackageFile(dir) {
				seen[dir] = true
				rel, err := filepath.Rel(root, dir)
				if err != nil {
					return err
				}
				paths = append(paths, filepath.ToSlash(rel))
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

func hasPackageFile(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		return true
	}
	return false
}
