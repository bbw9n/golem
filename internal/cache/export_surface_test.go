package cache

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/bbw9n/golem/internal/semantic"
)

func TestExportSurfaceCacheRoundTrip(t *testing.T) {
	cache := NewExportSurfaceCache(t.TempDir())
	want := semantic.ExportSurface{
		ImportPath: "fmt",
		Package:    "fmt",
		Symbols: []semantic.ImportedSymbol{{
			Name:   "Printf",
			Kind:   "func",
			Detail: "func Printf(format string, a ...any) (n int, err error)",
		}},
	}
	if err := cache.Store(context.Background(), want); err != nil {
		t.Fatal(err)
	}

	got, ok, err := cache.Load(context.Background(), "fmt")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("Load() missed stored surface")
	}
	if got.ImportPath != want.ImportPath || got.Package != want.Package || len(got.Symbols) != 1 || got.Symbols[0].Name != "Printf" {
		t.Fatalf("Load() = %+v, want %+v", got, want)
	}
}

func TestExportSurfaceCacheMiss(t *testing.T) {
	cache := NewExportSurfaceCache(t.TempDir())
	_, ok, err := cache.Load(context.Background(), "fmt")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("Load() hit empty cache")
	}
}

func TestExportSurfaceCacheRejectsMismatchedMetadata(t *testing.T) {
	cache := NewExportSurfaceCache(t.TempDir())
	filename := cache.filename("fmt")
	if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
		t.Fatal(err)
	}
	record := exportSurfaceRecord{
		SchemaVersion: schemaVersion,
		GoVersion:     runtime.Version(),
		ImportPath:    "math",
		Surface: semantic.ExportSurface{
			ImportPath: "math",
			Package:    "math",
		},
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, data, 0o644); err != nil {
		t.Fatal(err)
	}

	_, ok, err := cache.Load(context.Background(), "fmt")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("Load() accepted mismatched import path metadata")
	}
}

func TestExportSurfaceCacheRejectsLegacyBareSurface(t *testing.T) {
	cache := NewExportSurfaceCache(t.TempDir())
	filename := cache.filename("fmt")
	if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(semantic.ExportSurface{ImportPath: "fmt", Package: "fmt"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, data, 0o644); err != nil {
		t.Fatal(err)
	}

	_, ok, err := cache.Load(context.Background(), "fmt")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("Load() accepted legacy cache file without metadata")
	}
}
