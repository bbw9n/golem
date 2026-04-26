package semantic

import (
	"context"
	"testing"
)

func TestDirectImportPathResolvesQualifier(t *testing.T) {
	got, err := DirectImportPath(context.Background(), File{
		URI: "file:///sample.go",
		Content: []byte(`package sample

import "fmt"
`),
	}, "fmt")
	if err != nil {
		t.Fatal(err)
	}
	if got != "fmt" {
		t.Fatalf("DirectImportPath = %q, want fmt", got)
	}
}

func TestExportSurfaceForImportPathReturnsExportedSymbols(t *testing.T) {
	got, err := ExportSurfaceForImportPath(context.Background(), "fmt")
	if err != nil {
		t.Fatal(err)
	}
	if got.ImportPath != "fmt" || got.Package != "fmt" {
		t.Fatalf("surface package = %q/%q, want fmt/fmt", got.ImportPath, got.Package)
	}
	if !hasImportedSymbol(got.Symbols, "Printf") {
		t.Fatalf("DirectImportExportSurface = %+v, want Printf", got)
	}
	if hasImportedSymbol(got.Symbols, "printArg") {
		t.Fatalf("DirectImportExportSurface included unexported symbol: %+v", got)
	}
}

func TestDirectImportPathRespectsImportAlias(t *testing.T) {
	got, err := DirectImportPath(context.Background(), File{
		URI: "file:///sample.go",
		Content: []byte(`package sample

import f "fmt"
`),
	}, "f")
	if err != nil {
		t.Fatal(err)
	}
	if got != "fmt" {
		t.Fatalf("DirectImportPath = %q, want fmt", got)
	}

	got, err = DirectImportPath(context.Background(), File{
		URI: "file:///sample.go",
		Content: []byte(`package sample

import f "fmt"
`),
	}, "fmt")
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("DirectImportPath for non-local qualifier = %q, want empty", got)
	}
}

func hasImportedSymbol(symbols []ImportedSymbol, name string) bool {
	for _, symbol := range symbols {
		if symbol.Name == name {
			return true
		}
	}
	return false
}
