package workspace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	golemfile "github.com/bbw9n/golem/internal/file"
)

func TestBuildConfigTagSatisfied(t *testing.T) {
	config := BuildConfig{
		GOOS:       "linux",
		GOARCH:     "arm64",
		CGOEnabled: "1",
		Tags:       []string{"integration"},
	}
	for _, tag := range []string{"linux", "arm64", "cgo", "integration"} {
		if !config.TagSatisfied(tag) {
			t.Fatalf("TagSatisfied(%q) = false, want true", tag)
		}
	}
	if config.TagSatisfied("darwin") {
		t.Fatal("TagSatisfied(darwin) = true, want false")
	}
}

func TestBuildConfigFilenameIncluded(t *testing.T) {
	config := BuildConfig{GOOS: "linux", GOARCH: "amd64"}
	tests := []struct {
		id   golemfile.ID
		want bool
	}{
		{"file:///plain.go", true},
		{"file:///feature_linux.go", true},
		{"file:///feature_darwin.go", false},
		{"file:///feature_amd64.go", true},
		{"file:///feature_arm64.go", false},
		{"file:///feature_linux_amd64.go", true},
		{"file:///feature_linux_arm64.go", false},
		{"file:///feature_darwin_amd64.go", false},
	}

	for _, tt := range tests {
		if got := config.FilenameIncluded(tt.id); got != tt.want {
			t.Fatalf("FilenameIncluded(%q) = %v, want %v", tt.id, got, tt.want)
		}
	}
}

func TestPackageInfoIncludesModuleRootAndBuildConfig(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/sample\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	id := golemfile.ID(FileURI(filepath.Join(root, "pkg", "sample.go")))
	info := NewPackageInfo(id, "sample", BuildConfig{
		GOOS:       "linux",
		GOARCH:     "amd64",
		CGOEnabled: "0",
		Tags:       []string{"integration", "race"},
	})

	wantRoot := FileURI(root)
	if info.ModuleRoot != wantRoot {
		t.Fatalf("ModuleRoot = %q, want %q", info.ModuleRoot, wantRoot)
	}
	wantID := wantRoot + "|" + FileDir(id) + "#sample|regular|goos=linux;goarch=amd64;tags=integration,race;cgo=0"
	if info.ID() != wantID {
		t.Fatalf("ID = %q, want %q", info.ID(), wantID)
	}
}

func TestScanPackageDirReturnsGoFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package sample\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("skip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "nested", "b.go"), []byte("package nested\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	files, err := ScanPackageDir(FileURI(root))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("ScanPackageDir returned %d files, want 1", len(files))
	}
	if files[0].ID != golemfile.ID(FileURI(filepath.Join(root, "a.go"))) {
		t.Fatalf("ScanPackageDir ID = %q, want a.go", files[0].ID)
	}
}

func TestScanWorkspaceReturnsRecursiveGoFilesAndSkipsHeavyDirs(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"pkg", "vendor/dep", "testdata/sample", ".git/hooks"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"main.go":              "package main\n",
		"pkg/lib.go":           "package pkg\n",
		"vendor/dep/dep.go":    "package dep\n",
		"testdata/sample/x.go": "package sample\n",
		".git/hooks/hook.go":   "package hooks\n",
		"README.md":            "skip\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got, err := ScanWorkspace(FileURI(root))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("ScanWorkspace returned %d files, want 2", len(got))
	}
	wantIDs := []golemfile.ID{
		golemfile.ID(FileURI(filepath.Join(root, "main.go"))),
		golemfile.ID(FileURI(filepath.Join(root, "pkg", "lib.go"))),
	}
	for i, want := range wantIDs {
		if got[i].ID != want {
			t.Fatalf("ScanWorkspace[%d] = %q, want %q", i, got[i].ID, want)
		}
	}
}

func TestModuleImportPathsReturnsPackageDirs(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/project\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"cmd/app", "internal/tool", "vendor/dep", "testdata/sample"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"main.go":                   "package project\n",
		"cmd/app/main.go":           "package main\n",
		"internal/tool/tool.go":     "package tool\n",
		"vendor/dep/dep.go":         "package dep\n",
		"testdata/sample/sample.go": "package sample\n",
		"only_test.go":              "package project\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got, err := ModuleImportPaths(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"example.com/project",
		"example.com/project/cmd/app",
		"example.com/project/internal/tool",
	}
	if len(got) != len(want) {
		t.Fatalf("ModuleImportPaths = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ModuleImportPaths[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestParseBuildConfigOptions(t *testing.T) {
	data, err := json.Marshal(map[string]any{
		"build": map[string]any{
			"goos":       "linux",
			"goarch":     "arm64",
			"cgoEnabled": "1",
			"buildTags":  []string{"zeta", "alpha", "alpha"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := ParseBuildConfigOptions(data, BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}

	want := "goos=linux;goarch=arm64;tags=alpha,zeta;cgo=1"
	if got.String() != want {
		t.Fatalf("build config = %q, want %q", got.String(), want)
	}
}
