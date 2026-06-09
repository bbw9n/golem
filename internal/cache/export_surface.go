package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"

	"github.com/bbw9n/golem/internal/semantic"
)

const schemaVersion = "v1"

type exportSurfaceRecord struct {
	SchemaVersion string                 `json:"schemaVersion"`
	GoVersion     string                 `json:"goVersion"`
	ImportPath    string                 `json:"importPath"`
	Surface       semantic.ExportSurface `json:"surface"`
}

type ExportSurfaceCache struct {
	root string
}

func NewExportSurfaceCache(root string) ExportSurfaceCache {
	return ExportSurfaceCache{root: root}
}

func DefaultExportSurfaceCache() ExportSurfaceCache {
	if goCache := os.Getenv("GOCACHE"); goCache != "" {
		return NewExportSurfaceCache(filepath.Join(goCache, "golem", "export-surfaces"))
	}
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	return NewExportSurfaceCache(filepath.Join(base, "golem", "export-surfaces"))
}

func (c ExportSurfaceCache) Load(ctx context.Context, importPath string) (semantic.ExportSurface, bool, error) {
	if err := ctx.Err(); err != nil {
		return semantic.ExportSurface{}, false, err
	}
	data, err := os.ReadFile(c.filename(importPath))
	if err != nil {
		if os.IsNotExist(err) {
			return semantic.ExportSurface{}, false, nil
		}
		return semantic.ExportSurface{}, false, err
	}
	var record exportSurfaceRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return semantic.ExportSurface{}, false, nil
	}
	if record.SchemaVersion != schemaVersion ||
		record.GoVersion != runtime.Version() ||
		record.ImportPath != importPath ||
		record.Surface.ImportPath != importPath {
		return semantic.ExportSurface{}, false, nil
	}
	return record.Surface, true, nil
}

func (c ExportSurfaceCache) Store(ctx context.Context, surface semantic.ExportSurface) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if surface.ImportPath == "" {
		return nil
	}
	filename := c.filename(surface.ImportPath)
	if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
		return err
	}
	record := exportSurfaceRecord{
		SchemaVersion: schemaVersion,
		GoVersion:     runtime.Version(),
		ImportPath:    surface.ImportPath,
		Surface:       surface,
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return os.WriteFile(filename, data, 0o644)
}

func (c ExportSurfaceCache) filename(importPath string) string {
	sum := sha256.Sum256([]byte(runtime.Version() + "\x00" + importPath))
	return filepath.Join(c.root, schemaVersion, hex.EncodeToString(sum[:])+".json")
}
