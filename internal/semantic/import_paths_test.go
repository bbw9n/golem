package semantic

import (
	"context"
	"testing"
)

func TestStandardImportPathsIncludesStdlibPackages(t *testing.T) {
	paths, err := StandardImportPaths(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !hasImportPath(paths, "fmt") {
		t.Fatal("StandardImportPaths missing fmt")
	}
	if !hasImportPath(paths, "net/http") {
		t.Fatal("StandardImportPaths missing net/http")
	}
}

func hasImportPath(paths []string, path string) bool {
	for _, candidate := range paths {
		if candidate == path {
			return true
		}
	}
	return false
}
