package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bbw9n/golem/internal/cache"
	"github.com/bbw9n/golem/internal/db"
	golemfile "github.com/bbw9n/golem/internal/file"
	"github.com/bbw9n/golem/internal/semantic"
	"github.com/bbw9n/golem/internal/workspace"
)

func TestDebugLoggingEnabledFromEnv(t *testing.T) {
	t.Setenv("GOLEM_LSP_DEBUG", "1")

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	if !server.debug {
		t.Fatal("debug logging disabled, want enabled")
	}
}

func TestLogDebugTraceIncludesQueryDeltas(t *testing.T) {
	var logs bytes.Buffer
	server := NewServer(nil, io.Discard, log.New(&logs, "", 0))
	server.debug = true
	ctx := db.WithRecorder(context.Background())

	trace := server.beginDebugTrace()
	_, err := db.Get(ctx, server.db, db.QueryKey{Kind: "test.query", Key: "debug"}, func(context.Context) (int, error) {
		return 1, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	server.logDebugTrace("request", "textDocument/completion", json.RawMessage(`1`), trace, err)

	got := logs.String()
	for _, want := range []string{
		"debug lsp.request",
		"method=textDocument/completion",
		`id="1"`,
		"status=ok",
		"test.query:debug{hit=0 miss=1",
		"compute=",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("debug log = %q, want substring %q", got, want)
		}
	}
}

func TestDefinitionFindsSameFileTopLevelDeclaration(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID("file:///sample.go")
	server.db.SetFile(id, 1, []byte(`package sample

type Thing struct{}

func Use() {
	Thing{}
}
`))

	got, err := server.definition(context.Background(), id, position{Line: 5, Character: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil")
	}
	if got.URI != string(id) {
		t.Fatalf("definition URI = %q, want %q", got.URI, id)
	}
	if got.Range.Start.Line != 2 {
		t.Fatalf("definition line = %d, want 2", got.Range.Start.Line)
	}
}

func TestDefinitionFindsSamePackageDeclaration(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	defID := golemfile.ID("file:///def.go")
	useID := golemfile.ID("file:///use.go")

	server.db.SetFile(defID, 1, []byte(`package sample

type Thing struct{}
`))
	server.db.SetFile(useID, 1, []byte(`package sample

func Use() {
	Thing{}
}
`))

	got, err := server.definition(context.Background(), useID, position{Line: 3, Character: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil")
	}
	if got.URI != string(defID) {
		t.Fatalf("definition URI = %q, want %q", got.URI, defID)
	}
	if got.Range.Start.Line != 2 {
		t.Fatalf("definition line = %d, want 2", got.Range.Start.Line)
	}
}

func TestDefinitionFindsCurrentModuleImportedDeclaration(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/project\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	libDir := filepath.Join(root, "lib")
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}
	defFile := filepath.Join(libDir, "lib.go")
	if err := os.WriteFile(defFile, []byte(`package lib

type Widget struct{}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	useID := golemfile.ID(workspace.FileURI(filepath.Join(root, "main.go")))
	server.db.SetFile(useID, 1, []byte(`package main

import "example.com/project/lib"

func Use() {
	_ = lib.Widget{}
}
`))

	got, err := server.definition(context.Background(), useID, position{Line: 5, Character: 10})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil")
	}
	if got.URI != workspace.FileURI(defFile) {
		t.Fatalf("definition URI = %q, want %q", got.URI, workspace.FileURI(defFile))
	}
	if got.Range.Start.Line != 2 {
		t.Fatalf("definition line = %d, want 2", got.Range.Start.Line)
	}
}

func TestDefinitionFindsAliasedCurrentModuleImport(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/project\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	widgetsDir := filepath.Join(root, "pkg", "widgets")
	if err := os.MkdirAll(widgetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	defFile := filepath.Join(widgetsDir, "widgets.go")
	if err := os.WriteFile(defFile, []byte(`package widgets

const Answer = 42
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	useID := golemfile.ID(workspace.FileURI(filepath.Join(root, "main.go")))
	server.db.SetFile(useID, 1, []byte(`package main

import w "example.com/project/pkg/widgets"

func Use() {
	_ = w.Answer
}
`))

	got, err := server.definition(context.Background(), useID, position{Line: 5, Character: 8})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil")
	}
	if got.URI != workspace.FileURI(defFile) {
		t.Fatalf("definition URI = %q, want %q", got.URI, workspace.FileURI(defFile))
	}
}

func TestDefinitionFindsImportedMethodExpression(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/project\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	libDir := filepath.Join(root, "lib")
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}
	defFile := filepath.Join(libDir, "lib.go")
	if err := os.WriteFile(defFile, []byte(`package lib

type Widget struct{}

func (Widget) Build() {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	useID := golemfile.ID(workspace.FileURI(filepath.Join(root, "main.go")))
	server.db.SetFile(useID, 1, []byte(`package main

import "example.com/project/lib"

func Use() {
	_ = lib.Widget.Build
}
`))

	got, err := server.definition(context.Background(), useID, position{Line: 5, Character: 18})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil")
	}
	if got.URI != workspace.FileURI(defFile) {
		t.Fatalf("definition URI = %q, want %q", got.URI, workspace.FileURI(defFile))
	}
	if got.Range.Start.Line != 4 {
		t.Fatalf("definition line = %d, want 4", got.Range.Start.Line)
	}
}

func TestDefinitionFindsImportedReceiverMethodCall(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/project\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	libDir := filepath.Join(root, "lib")
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}
	defFile := filepath.Join(libDir, "lib.go")
	if err := os.WriteFile(defFile, []byte(`package lib

type Widget struct{}

func (Widget) Build() {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	useID := golemfile.ID(workspace.FileURI(filepath.Join(root, "main.go")))
	server.db.SetFile(useID, 1, []byte(`package main

import "example.com/project/lib"

func Use() {
    var w lib.Widget
    w.Build()
}
`))

	got, err := server.definition(context.Background(), useID, position{Line: 6, Character: 6})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil")
	}
	if got.URI != workspace.FileURI(defFile) {
		t.Fatalf("definition URI = %q, want %q", got.URI, workspace.FileURI(defFile))
	}
	if got.Range.Start.Line != 4 {
		t.Fatalf("definition line = %d, want 4", got.Range.Start.Line)
	}
}

func TestDefinitionFindsStandardLibraryDeclaration(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID("file:///main.go")
	server.db.SetFile(id, 1, []byte(`package main

import "fmt"

func Use() {
	_ = fmt.Println
}
`))

	got, err := server.definition(context.Background(), id, position{Line: 5, Character: 9})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil")
	}
	wantPrefix := workspace.FileURI(filepath.Join(runtime.GOROOT(), "src", "fmt"))
	if !strings.HasPrefix(got.URI, wantPrefix) {
		t.Fatalf("definition URI = %q, want prefix %q", got.URI, wantPrefix)
	}
	if got.Range.Start.Line <= 0 {
		t.Fatalf("definition line = %d, want positive line", got.Range.Start.Line)
	}
}

func TestDefinitionFindsDependencyModuleDeclaration(t *testing.T) {
	root := t.TempDir()
	modCache := t.TempDir()
	t.Setenv("GOMODCACHE", modCache)

	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(`module example.com/project

require github.com/acme/dep v1.2.3
`), 0o644); err != nil {
		t.Fatal(err)
	}
	depDir := filepath.Join(modCache, "github.com", "acme", "dep@v1.2.3", "pkg")
	if err := os.MkdirAll(depDir, 0o755); err != nil {
		t.Fatal(err)
	}
	defFile := filepath.Join(depDir, "dep.go")
	if err := os.WriteFile(defFile, []byte(`package pkg

func Build() {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	useID := golemfile.ID(workspace.FileURI(filepath.Join(root, "main.go")))
	server.db.SetFile(useID, 1, []byte(`package main

import "github.com/acme/dep/pkg"

func Use() {
	pkg.Build()
}
`))

	got, err := server.definition(context.Background(), useID, position{Line: 5, Character: 6})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil")
	}
	if got.URI != workspace.FileURI(defFile) {
		t.Fatalf("definition URI = %q, want %q", got.URI, workspace.FileURI(defFile))
	}
	if got.Range.Start.Line != 2 {
		t.Fatalf("definition line = %d, want 2", got.Range.Start.Line)
	}
}

func TestDefinitionFindsVendorDeclaration(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/project\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	vendorPkg := filepath.Join(root, "vendor", "github.com", "acme", "dep", "pkg")
	if err := os.MkdirAll(vendorPkg, 0o755); err != nil {
		t.Fatal(err)
	}
	defFile := filepath.Join(vendorPkg, "pkg.go")
	if err := os.WriteFile(defFile, []byte(`package pkg

func Build() {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	useID := golemfile.ID(workspace.FileURI(filepath.Join(root, "main.go")))
	server.db.SetFile(useID, 1, []byte(`package main

import "github.com/acme/dep/pkg"

func Use() {
	pkg.Build()
}
`))

	got, err := server.definition(context.Background(), useID, position{Line: 5, Character: 6})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil")
	}
	if got.URI != workspace.FileURI(defFile) {
		t.Fatalf("definition URI = %q, want %q", got.URI, workspace.FileURI(defFile))
	}
}

func TestDefinitionFindsGoWorkSiblingModuleDeclaration(t *testing.T) {
	root := t.TempDir()
	app := filepath.Join(root, "app")
	sharedPkg := filepath.Join(root, "shared", "pkg")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sharedPkg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.work"), []byte(`go 1.22

use (
	./app
	./shared
)
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "go.mod"), []byte("module example.com/app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "shared", "go.mod"), []byte("module example.com/shared\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	defFile := filepath.Join(sharedPkg, "pkg.go")
	if err := os.WriteFile(defFile, []byte(`package pkg

type Shared struct{}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	useID := golemfile.ID(workspace.FileURI(filepath.Join(app, "main.go")))
	server.db.SetFile(useID, 1, []byte(`package main

import "example.com/shared/pkg"

func Use() {
	_ = pkg.Shared{}
}
`))

	got, err := server.definition(context.Background(), useID, position{Line: 5, Character: 9})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil")
	}
	if got.URI != workspace.FileURI(defFile) {
		t.Fatalf("definition URI = %q, want %q", got.URI, workspace.FileURI(defFile))
	}
}

func TestReferencesFindsPackageLocalUses(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	defID := golemfile.ID("file:///def.go")
	useID := golemfile.ID("file:///use.go")

	server.db.SetFile(defID, 1, []byte(`package sample

type Thing struct{}
`))
	server.db.SetFile(useID, 1, []byte(`package sample

func Build() Thing {
	return Thing{}
}
`))

	got, err := server.references(context.Background(), useID, position{Line: 2, Character: 13}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("references returned %d locations, want 3: %+v", len(got), got)
	}
	if got[0].URI != string(defID) || got[0].Range.Start.Line != 2 {
		t.Fatalf("first reference = %+v, want declaration in def.go:2", got[0])
	}
}

func TestReferencesCanExcludeDeclaration(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID("file:///sample.go")
	server.db.SetFile(id, 1, []byte(`package sample

func Use() {
	count := 1
	_ = count
}
`))

	got, err := server.references(context.Background(), id, position{Line: 4, Character: 6}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("references returned %d locations, want one use: %+v", len(got), got)
	}
	if got[0].Range.Start.Line != 4 {
		t.Fatalf("reference line = %d, want 4", got[0].Range.Start.Line)
	}
}

func TestRenameBuildsPackageLocalWorkspaceEdit(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	defID := golemfile.ID("file:///def.go")
	useID := golemfile.ID("file:///use.go")

	server.db.SetFile(defID, 1, []byte(`package sample

type Thing struct{}
`))
	server.db.SetFile(useID, 1, []byte(`package sample

func Build() Thing {
	return Thing{}
}
`))

	got, err := server.rename(context.Background(), useID, position{Line: 2, Character: 13}, "Widget")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Changes) != 2 {
		t.Fatalf("rename touched %d files, want 2: %+v", len(got.Changes), got.Changes)
	}
	if len(got.Changes[string(defID)]) != 1 {
		t.Fatalf("definition file edits = %+v, want one edit", got.Changes[string(defID)])
	}
	if len(got.Changes[string(useID)]) != 2 {
		t.Fatalf("use file edits = %+v, want two edits", got.Changes[string(useID)])
	}
	for uri, edits := range got.Changes {
		for _, edit := range edits {
			if edit.NewText != "Widget" {
				t.Fatalf("edit for %s has newText %q, want Widget", uri, edit.NewText)
			}
		}
	}
}

func TestRenameRejectsInvalidIdentifier(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID("file:///sample.go")
	server.db.SetFile(id, 1, []byte(`package sample

func Use() {
	count := 1
	_ = count
}
`))

	if _, err := server.rename(context.Background(), id, position{Line: 4, Character: 6}, "not valid"); err == nil {
		t.Fatal("rename accepted invalid identifier")
	}
	if _, err := server.rename(context.Background(), id, position{Line: 4, Character: 6}, "_"); err == nil {
		t.Fatal("rename accepted blank identifier")
	}
}

func TestDefinitionFindsClosedSamePackageDeclarationOnDisk(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/sample\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	defFile := filepath.Join(root, "def.go")
	if err := os.WriteFile(defFile, []byte(`package sample

type Thing struct{}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	useID := golemfile.ID(workspace.FileURI(filepath.Join(root, "use.go")))
	server.db.SetFile(useID, 1, []byte(`package sample

func Use() {
	Thing{}
}
`))

	got, err := server.definition(context.Background(), useID, position{Line: 3, Character: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil")
	}
	if got.URI != workspace.FileURI(defFile) {
		t.Fatalf("definition URI = %q, want %q", got.URI, workspace.FileURI(defFile))
	}
}

func TestOpenOverlayWinsOverDiskPackageScan(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/sample\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	defFile := filepath.Join(root, "def.go")
	if err := os.WriteFile(defFile, []byte(`package sample

type DiskThing struct{}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	defID := golemfile.ID(workspace.FileURI(defFile))
	useID := golemfile.ID(workspace.FileURI(filepath.Join(root, "use.go")))
	server.setOpen(defID, true)
	server.db.SetFile(defID, 1, []byte(`package sample

type OpenThing struct{}
`))
	server.db.SetFile(useID, 1, []byte(`package sample

func Use() {
	OpenThing{}
}
`))

	got, err := server.definition(context.Background(), useID, position{Line: 3, Character: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil")
	}
	if got.URI != string(defID) {
		t.Fatalf("definition URI = %q, want %q", got.URI, defID)
	}
}

func TestWorkspaceSymbolsScansWorkspaceRootsOnDemand(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/sample\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "root.go"), []byte(`package sample

type RootThing struct{}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "pkg.go"), []byte(`package pkg

func PackageThing() {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	server.setWorkspaceRoots([]string{workspace.FileURI(root)})

	got, err := server.workspaceSymbols(context.Background(), "Thing")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("workspaceSymbols returned %d symbols, want 2: %+v", len(got), got)
	}
	names := map[string]bool{}
	for _, symbol := range got {
		names[symbol.Name] = true
	}
	if !names["RootThing"] || !names["PackageThing"] {
		t.Fatalf("workspaceSymbols names = %+v, want RootThing and PackageThing", names)
	}
}

func TestWorkspaceSymbolsUsesOpenOverlay(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/sample\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "thing.go")
	if err := os.WriteFile(file, []byte(`package sample

type DiskThing struct{}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	server.setWorkspaceRoots([]string{workspace.FileURI(root)})
	id := golemfile.ID(workspace.FileURI(file))
	server.setOpen(id, true)
	server.db.SetFile(id, 1, []byte(`package sample

type OpenThing struct{}
`))

	got, err := server.workspaceSymbols(context.Background(), "Thing")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("workspaceSymbols returned %d symbols, want 1: %+v", len(got), got)
	}
	if got[0].Name != "OpenThing" {
		t.Fatalf("workspaceSymbols name = %q, want OpenThing", got[0].Name)
	}
}

func TestWorkspaceSymbolsReconcilesDeletedDiskFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/sample\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "thing.go")
	if err := os.WriteFile(file, []byte(`package sample

type DeletedThing struct{}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	server.setWorkspaceRoots([]string{workspace.FileURI(root)})
	got, err := server.workspaceSymbols(context.Background(), "DeletedThing")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("workspaceSymbols returned %d symbols before delete, want 1", len(got))
	}

	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	got, err = server.workspaceSymbols(context.Background(), "DeletedThing")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("workspaceSymbols returned stale deleted symbol: %+v", got)
	}
}

func TestWatchedFileChangesUpdateDiskBackedFiles(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "thing.go")
	id := golemfile.ID(workspace.FileURI(file))
	if err := os.WriteFile(file, []byte(`package sample

type WatchedThing struct{}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	if err := server.applyWatchedFileChanges(context.Background(), []fileEvent{{
		URI:  string(id),
		Type: fileChangeTypeCreated,
	}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := server.db.File(id); !ok {
		t.Fatal("watched create did not load file into DB")
	}

	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := server.applyWatchedFileChanges(context.Background(), []fileEvent{{
		URI:  string(id),
		Type: fileChangeTypeDeleted,
	}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := server.db.File(id); ok {
		t.Fatal("watched delete left stale file in DB")
	}
}

func TestWatchedFileChangesPreserveOpenOverlay(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "thing.go")
	id := golemfile.ID(workspace.FileURI(file))
	if err := os.WriteFile(file, []byte("package disk\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	server.setOpen(id, true)
	server.db.SetFile(id, 7, []byte("package overlay\n"))
	if err := server.applyWatchedFileChanges(context.Background(), []fileEvent{{
		URI:  string(id),
		Type: fileChangeTypeChanged,
	}}); err != nil {
		t.Fatal(err)
	}
	snapshot, ok := server.db.File(id)
	if !ok {
		t.Fatal("open overlay missing after watched change")
	}
	if snapshot.Version != 7 || string(snapshot.Content) != "package overlay\n" {
		t.Fatalf("watched change replaced open overlay: version=%d content=%q", snapshot.Version, snapshot.Content)
	}
}

func TestWatchedGoModChangeInvalidatesImportPathCompletion(t *testing.T) {
	root := t.TempDir()
	goMod := filepath.Join(root, "go.mod")
	if err := os.WriteFile(goMod, []byte("module example.com/old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pkgDir := filepath.Join(root, "pkg")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "pkg.go"), []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID(workspace.FileURI(filepath.Join(root, "main.go")))
	server.db.SetFile(id, 1, []byte(`package main

import "example.com/old/p"
`))
	got, err := server.completion(context.Background(), id, position{Line: 2, Character: 24})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCompletionItem(got.Items, "example.com/old/pkg") {
		t.Fatalf("completion items = %+v, want old module import", got.Items)
	}

	if err := os.WriteFile(goMod, []byte("module example.com/new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := server.applyWatchedFileChanges(context.Background(), []fileEvent{{
		URI:  workspace.FileURI(goMod),
		Type: fileChangeTypeChanged,
	}}); err != nil {
		t.Fatal(err)
	}
	server.db.SetFile(id, 2, []byte(`package main

import "example.com/new/p"
`))
	got, err = server.completion(context.Background(), id, position{Line: 2, Character: 24})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCompletionItem(got.Items, "example.com/new/pkg") {
		t.Fatalf("completion items = %+v, want new module import after go.mod change", got.Items)
	}
}

func TestInitializeStoresWorkspaceRootsAndAdvertisesWorkspaceSymbols(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	root := workspace.FileURI(t.TempDir())
	params, err := json.Marshal(initializeParams{
		WorkspaceFolders: []workspaceFolder{{URI: root}},
	})
	if err != nil {
		t.Fatal(err)
	}

	result, responseErr := server.handleRequest(context.Background(), requestMessage{
		Method: "initialize",
		Params: params,
	})
	if responseErr != nil {
		t.Fatalf("initialize response error: %+v", responseErr)
	}

	initResult, ok := result.(initializeResult)
	if !ok {
		t.Fatalf("initialize result type = %T, want initializeResult", result)
	}
	if !initResult.Capabilities.WorkspaceSymbolProvider {
		t.Fatal("WorkspaceSymbolProvider = false, want true")
	}
	if !initResult.Capabilities.ReferencesProvider {
		t.Fatal("ReferencesProvider = false, want true")
	}
	if !initResult.Capabilities.RenameProvider {
		t.Fatal("RenameProvider = false, want true")
	}
	if len(initResult.Capabilities.CompletionProvider.TriggerCharacters) != 0 {
		t.Fatalf("CompletionProvider = %+v, want empty options", initResult.Capabilities.CompletionProvider)
	}
	roots := server.currentWorkspaceRoots()
	if len(roots) != 1 || roots[0] != root {
		t.Fatalf("workspace roots = %+v, want [%q]", roots, root)
	}
}

func TestDidOpenPublishesParseDiagnostics(t *testing.T) {
	var out bytes.Buffer
	server := NewServer(nil, &out, log.New(io.Discard, "", 0))
	id := "file:///broken.go"
	params, err := json.Marshal(didOpenTextDocumentParams{
		TextDocument: textDocumentItem{
			URI:        id,
			LanguageID: "go",
			Version:    1,
			Text: `package sample

func Broken( {
}
`,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := server.handleNotification(context.Background(), requestMessage{
		Method: "textDocument/didOpen",
		Params: params,
	}); err != nil {
		t.Fatal(err)
	}

	payload, err := readMessage(bufio.NewReader(&out))
	if err != nil {
		t.Fatal(err)
	}
	var notification notificationMessage
	if err := json.Unmarshal(payload, &notification); err != nil {
		t.Fatal(err)
	}
	if notification.Method != "textDocument/publishDiagnostics" {
		t.Fatalf("notification method = %q, want publishDiagnostics", notification.Method)
	}
	data, err := json.Marshal(notification.Params)
	if err != nil {
		t.Fatal(err)
	}
	var published publishDiagnosticsParams
	if err := json.Unmarshal(data, &published); err != nil {
		t.Fatal(err)
	}
	if published.URI != id {
		t.Fatalf("diagnostic URI = %q, want %q", published.URI, id)
	}
	if len(published.Diagnostics) == 0 {
		t.Fatal("published no diagnostics, want parser error")
	}
	if published.Diagnostics[0].Severity != diagnosticSeverityError {
		t.Fatalf("diagnostic severity = %d, want error", published.Diagnostics[0].Severity)
	}
}

func TestDidOpenPublishesTypeDiagnostics(t *testing.T) {
	var out bytes.Buffer
	server := NewServer(nil, &out, log.New(io.Discard, "", 0))
	id := "file:///typed.go"
	params, err := json.Marshal(didOpenTextDocumentParams{
		TextDocument: textDocumentItem{
			URI:        id,
			LanguageID: "go",
			Version:    1,
			Text: `package sample

func Use() {
	var count int = "nope"
	_ = count
}
`,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := server.handleNotification(context.Background(), requestMessage{
		Method: "textDocument/didOpen",
		Params: params,
	}); err != nil {
		t.Fatal(err)
	}

	payload, err := readMessage(bufio.NewReader(&out))
	if err != nil {
		t.Fatal(err)
	}
	var notification notificationMessage
	if err := json.Unmarshal(payload, &notification); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(notification.Params)
	if err != nil {
		t.Fatal(err)
	}
	var published publishDiagnosticsParams
	if err := json.Unmarshal(data, &published); err != nil {
		t.Fatal(err)
	}
	if len(published.Diagnostics) == 0 {
		t.Fatal("published no diagnostics, want type error")
	}
	found := false
	for _, diagnostic := range published.Diagnostics {
		if strings.Contains(diagnostic.Message, "string") && strings.Contains(diagnostic.Message, "int") {
			found = true
		}
	}
	if !found {
		t.Fatalf("diagnostics = %+v, want string/int type error", published.Diagnostics)
	}
}

func TestCompletionReturnsSamePackageDeclarations(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	defID := golemfile.ID("file:///def.go")
	useID := golemfile.ID("file:///use.go")

	server.db.SetFile(defID, 1, []byte(`package sample

type Thing struct{}
const Theme = "light"
var Count int
func BuildThing() {}
`))
	server.db.SetFile(useID, 1, []byte(`package sample

func Use() {
	Thi
}
`))

	got, err := server.completion(context.Background(), useID, position{Line: 3, Character: 4})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 1 {
		t.Fatalf("completion returned %d items, want 1: %+v", len(got.Items), got.Items)
	}
	if got.Items[0].Label != "Thing" {
		t.Fatalf("completion label = %q, want Thing", got.Items[0].Label)
	}
	if got.Items[0].Kind != completionItemKindStruct {
		t.Fatalf("completion kind = %d, want struct", got.Items[0].Kind)
	}
	if !strings.Contains(got.Items[0].Detail, "type") || !strings.Contains(got.Items[0].Detail, "Thing") {
		t.Fatalf("completion detail = %q, want type-aware detail", got.Items[0].Detail)
	}
	if got.Items[0].SortText == "" {
		t.Fatal("completion SortText is empty, want kind-ranked sort key")
	}
}

func TestCompletionReturnsTypeAwareFunctionDetails(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID("file:///sample.go")
	server.db.SetFile(id, 1, []byte(`package sample

type Thing struct{}

func BuildThing() Thing {
	return Thing{}
}

func Use() {
	Build
}
`))

	got, err := server.completion(context.Background(), id, position{Line: 9, Character: 6})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 1 {
		t.Fatalf("completion returned %d items, want 1: %+v", len(got.Items), got.Items)
	}
	item := got.Items[0]
	if item.Label != "BuildThing" {
		t.Fatalf("completion label = %q, want BuildThing", item.Label)
	}
	if item.Kind != completionItemKindFunction {
		t.Fatalf("completion kind = %d, want function", item.Kind)
	}
	if !strings.Contains(item.Detail, "func") || !strings.Contains(item.Detail, "Thing") {
		t.Fatalf("completion detail = %q, want function signature", item.Detail)
	}
	if !strings.HasPrefix(item.SortText, "1_") {
		t.Fatalf("completion SortText = %q, want function rank", item.SortText)
	}
}

func TestCompletionFindsClosedPackageDeclarationsOnDisk(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/sample\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "def.go"), []byte(`package sample

type DiskThing struct{}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	useID := golemfile.ID(workspace.FileURI(filepath.Join(root, "use.go")))
	server.db.SetFile(useID, 1, []byte(`package sample

func Use() {
	Disk
}
`))

	got, err := server.completion(context.Background(), useID, position{Line: 3, Character: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 1 || got.Items[0].Label != "DiskThing" {
		t.Fatalf("completion items = %+v, want DiskThing", got.Items)
	}
}

func TestCompletionRespectsBuildConstraints(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	defID := golemfile.ID("file:///def.go")
	useID := golemfile.ID("file:///use.go")

	server.db.SetFile(defID, 1, []byte(`//go:build integration

package sample

type IntegrationThing struct{}
`))
	server.db.SetFile(useID, 1, []byte(`package sample

func Use() {
	Integration
}
`))

	got, err := server.completion(context.Background(), useID, position{Line: 3, Character: 12})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 0 {
		t.Fatalf("completion from excluded file = %+v, want none", got.Items)
	}

	server.setBuildConfig(workspace.BuildConfig{Tags: []string{"integration"}})
	got, err = server.completion(context.Background(), useID, position{Line: 3, Character: 12})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 1 || got.Items[0].Label != "IntegrationThing" {
		t.Fatalf("completion items = %+v, want IntegrationThing", got.Items)
	}
}

func TestCompletionReturnsDirectImportSelectorSymbols(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID("file:///sample.go")
	server.db.SetFile(id, 1, []byte(`package sample

import "fmt"

func Use() {
	fmt.Pr
}
`))

	got, err := server.completion(context.Background(), id, position{Line: 5, Character: 7})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCompletionItem(got.Items, "Printf") {
		t.Fatalf("completion items = %+v, want Printf", got.Items)
	}
	for _, item := range got.Items {
		if item.Label == "Printf" && item.Kind != completionItemKindFunction {
			t.Fatalf("Printf completion kind = %d, want function", item.Kind)
		}
	}
}

func TestCompletionReturnsDirectImportAliasSelectorSymbols(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID("file:///sample.go")
	server.db.SetFile(id, 1, []byte(`package sample

import f "fmt"

func Use() {
	f.Sprint
}
`))

	got, err := server.completion(context.Background(), id, position{Line: 5, Character: 8})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCompletionItem(got.Items, "Sprintf") {
		t.Fatalf("completion items = %+v, want Sprintf", got.Items)
	}
}

func TestCompletionReturnsStandardImportPaths(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID("file:///sample.go")
	server.db.SetFile(id, 1, []byte(`package sample

import "net/ht"
`))

	got, err := server.completion(context.Background(), id, position{Line: 2, Character: 14})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCompletionItem(got.Items, "net/http") {
		t.Fatalf("completion items = %+v, want net/http", got.Items)
	}
	for _, item := range got.Items {
		if item.Label == "net/http" && item.Kind != completionItemKindModule {
			t.Fatalf("net/http completion kind = %d, want module", item.Kind)
		}
	}
}

func TestCompletionReturnsStandardImportPathsInImportBlock(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID("file:///sample.go")
	server.db.SetFile(id, 1, []byte(`package sample

import (
	"enco"
)
`))

	got, err := server.completion(context.Background(), id, position{Line: 3, Character: 6})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCompletionItem(got.Items, "encoding/json") {
		t.Fatalf("completion items = %+v, want encoding/json", got.Items)
	}
}

func TestCompletionReturnsModuleImportPaths(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/project\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "internal", "tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "internal", "tool", "tool.go"), []byte("package tool\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID(workspace.FileURI(filepath.Join(root, "main.go")))
	server.db.SetFile(id, 1, []byte(`package main

import "example.com/project/internal/to"
`))

	got, err := server.completion(context.Background(), id, position{Line: 2, Character: 38})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCompletionItem(got.Items, "example.com/project/internal/tool") {
		t.Fatalf("completion items = %+v, want local module package", got.Items)
	}
}

func TestCompletionReturnsDependencyImportPaths(t *testing.T) {
	root := t.TempDir()
	modCache := t.TempDir()
	t.Setenv("GOMODCACHE", modCache)
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(`module example.com/project

require github.com/acme/dep v1.2.3
`), 0o644); err != nil {
		t.Fatal(err)
	}
	depPkg := filepath.Join(modCache, "github.com", "acme", "dep@v1.2.3", "pkg")
	if err := os.MkdirAll(depPkg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(depPkg, "pkg.go"), []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID(workspace.FileURI(filepath.Join(root, "main.go")))
	server.db.SetFile(id, 1, []byte(`package main

import "github.com/acme/dep/p"
`))

	got, err := server.completion(context.Background(), id, position{Line: 2, Character: 26})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCompletionItem(got.Items, "github.com/acme/dep/pkg") {
		t.Fatalf("completion items = %+v, want dependency module package", got.Items)
	}
}

func TestCompletionReturnsVendorImportPaths(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/project\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	vendorPkg := filepath.Join(root, "vendor", "github.com", "acme", "dep", "pkg")
	if err := os.MkdirAll(vendorPkg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vendorPkg, "pkg.go"), []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID(workspace.FileURI(filepath.Join(root, "main.go")))
	server.db.SetFile(id, 1, []byte(`package main

import "github.com/acme/dep/p"
`))

	got, err := server.completion(context.Background(), id, position{Line: 2, Character: 26})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCompletionItem(got.Items, "github.com/acme/dep/pkg") {
		t.Fatalf("completion items = %+v, want vendor package", got.Items)
	}
}

func TestCompletionReturnsGoWorkSiblingImportPaths(t *testing.T) {
	root := t.TempDir()
	app := filepath.Join(root, "app")
	sharedPkg := filepath.Join(root, "shared", "pkg")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sharedPkg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.work"), []byte(`go 1.22

use (
	./app
	./shared
)
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "go.mod"), []byte("module example.com/app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "shared", "go.mod"), []byte("module example.com/shared\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sharedPkg, "pkg.go"), []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID(workspace.FileURI(filepath.Join(app, "main.go")))
	server.db.SetFile(id, 1, []byte(`package main

import "example.com/shared/p"
`))

	got, err := server.completion(context.Background(), id, position{Line: 2, Character: 28})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCompletionItem(got.Items, "example.com/shared/pkg") {
		t.Fatalf("completion items = %+v, want go.work sibling package", got.Items)
	}
}

func TestDirectImportExportSurfaceIsPrefixIndependent(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID("file:///sample.go")
	server.db.SetFile(id, 1, []byte(`package sample

import "fmt"
`))

	surface, err := server.directImportExportSurface(context.Background(), id, "fmt")
	if err != nil {
		t.Fatal(err)
	}
	if surface.ImportPath != "fmt" {
		t.Fatalf("surface import path = %q, want fmt", surface.ImportPath)
	}
	if !hasImportedSurfaceSymbol(surface.Symbols, "Printf") || !hasImportedSurfaceSymbol(surface.Symbols, "Sprintf") {
		t.Fatalf("surface symbols missing Printf/Sprintf: %+v", surface.Symbols)
	}
}

func TestExportSurfaceForImportPathIsSharedAcrossFiles(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	firstID := golemfile.ID("file:///first.go")
	secondID := golemfile.ID("file:///second.go")
	server.db.SetFile(firstID, 1, []byte(`package sample

import "fmt"
`))
	server.db.SetFile(secondID, 1, []byte(`package sample

import f "fmt"
`))

	firstPath, err := server.directImportPath(context.Background(), firstID, "fmt")
	if err != nil {
		t.Fatal(err)
	}
	secondPath, err := server.directImportPath(context.Background(), secondID, "f")
	if err != nil {
		t.Fatal(err)
	}
	if firstPath != "fmt" || secondPath != "fmt" {
		t.Fatalf("import paths = %q/%q, want fmt/fmt", firstPath, secondPath)
	}

	firstSurface, err := server.exportSurfaceForImportPath(context.Background(), firstPath)
	if err != nil {
		t.Fatal(err)
	}
	secondSurface, err := server.exportSurfaceForImportPath(context.Background(), secondPath)
	if err != nil {
		t.Fatal(err)
	}
	if firstSurface.ImportPath != secondSurface.ImportPath || len(firstSurface.Symbols) != len(secondSurface.Symbols) {
		t.Fatalf("surfaces differ: first=%+v second=%+v", firstSurface, secondSurface)
	}
}

func TestExportSurfaceForImportPathUsesDiskCache(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	surfaceCache := cache.NewExportSurfaceCache(t.TempDir())
	server.setExportSurfaceCache(surfaceCache)
	want := semantic.ExportSurface{
		ImportPath: "fmt",
		Package:    "fmt",
		Symbols: []semantic.ImportedSymbol{{
			Name:   "CachedOnly",
			Kind:   "func",
			Detail: "func CachedOnly()",
		}},
	}
	if err := surfaceCache.Store(context.Background(), want); err != nil {
		t.Fatal(err)
	}

	got, err := server.exportSurfaceForImportPath(context.Background(), "fmt")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Symbols) != 1 || got.Symbols[0].Name != "CachedOnly" {
		t.Fatalf("exportSurfaceForImportPath = %+v, want cached surface", got)
	}
}

func hasCompletionItem(items []completionItem, label string) bool {
	for _, item := range items {
		if item.Label == label {
			return true
		}
	}
	return false
}

func hasImportedSurfaceSymbol(items []semantic.ImportedSymbol, label string) bool {
	for _, item := range items {
		if item.Name == label {
			return true
		}
	}
	return false
}

func TestHoverReturnsLocalVariableType(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	id := golemfile.ID("file:///sample.go")
	server.db.SetFile(id, 1, []byte(`package sample

func Use() {
	count := 1
	_ = count
}
`))

	got, err := server.hover(context.Background(), id, position{Line: 4, Character: 5})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("hover returned nil")
	}
	if !strings.Contains(got.Contents.Value, "count") || !strings.Contains(got.Contents.Value, "int") {
		t.Fatalf("hover contents = %q, want count int", got.Contents.Value)
	}
}

func TestHoverReturnsSamePackageTypeFromClosedFile(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/sample\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "def.go"), []byte(`package sample

type Thing struct{}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	useID := golemfile.ID(workspace.FileURI(filepath.Join(root, "use.go")))
	server.db.SetFile(useID, 1, []byte(`package sample

func Use() {
	_ = Thing{}
}
`))

	got, err := server.hover(context.Background(), useID, position{Line: 3, Character: 5})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("hover returned nil")
	}
	if !strings.Contains(got.Contents.Value, "Thing") {
		t.Fatalf("hover contents = %q, want Thing", got.Contents.Value)
	}
}

func TestDefinitionDoesNotCrossPackageDirectories(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	otherID := golemfile.ID("file:///other/def.go")
	useID := golemfile.ID("file:///current/use.go")

	server.db.SetFile(otherID, 1, []byte(`package sample

type Thing struct{}
`))
	server.db.SetFile(useID, 1, []byte(`package sample

func Use() {
	Thing{}
}
`))

	got, err := server.definition(context.Background(), useID, position{Line: 3, Character: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("definition crossed package directories: got %+v", got)
	}
}

func TestDefinitionRespectsBuildConstraints(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	defID := golemfile.ID("file:///def.go")
	useID := golemfile.ID("file:///use.go")

	server.db.SetFile(defID, 1, []byte(`//go:build integration

package sample

type Thing struct{}
`))
	server.db.SetFile(useID, 1, []byte(`package sample

func Use() {
	Thing{}
}
`))

	got, err := server.definition(context.Background(), useID, position{Line: 3, Character: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("definition from excluded file = %+v, want nil", got)
	}

	server.setBuildConfig(workspace.BuildConfig{Tags: []string{"integration"}})
	got, err = server.definition(context.Background(), useID, position{Line: 3, Character: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil after enabling build tag")
	}
	if got.URI != string(defID) {
		t.Fatalf("definition URI = %q, want %q", got.URI, defID)
	}
}

func TestDefinitionRespectsLegacyBuildConstraints(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	defID := golemfile.ID("file:///def.go")
	useID := golemfile.ID("file:///use.go")

	server.db.SetFile(defID, 1, []byte(`// +build integration

package sample

type Thing struct{}
`))
	server.db.SetFile(useID, 1, []byte(`package sample

func Use() {
	Thing{}
}
`))

	got, err := server.definition(context.Background(), useID, position{Line: 3, Character: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("definition from excluded legacy file = %+v, want nil", got)
	}

	server.setBuildConfig(workspace.BuildConfig{Tags: []string{"integration"}})
	got, err = server.definition(context.Background(), useID, position{Line: 3, Character: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil after enabling legacy build tag")
	}
}

func TestDefinitionRespectsFilenameConstraints(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	server.setBuildConfig(workspace.BuildConfig{GOOS: "linux", GOARCH: "amd64"})
	linuxID := golemfile.ID("file:///def_linux.go")
	darwinID := golemfile.ID("file:///def_darwin.go")
	useID := golemfile.ID("file:///use.go")

	server.db.SetFile(linuxID, 1, []byte(`package sample

type Thing struct{}
`))
	server.db.SetFile(darwinID, 1, []byte(`package sample

type Thing struct{}
`))
	server.db.SetFile(useID, 1, []byte(`package sample

func Use() {
	Thing{}
}
`))

	got, err := server.definition(context.Background(), useID, position{Line: 3, Character: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil")
	}
	if got.URI != string(linuxID) {
		t.Fatalf("definition URI = %q, want %q", got.URI, linuxID)
	}
}

func TestInternalTestVariantIncludesRegularPackageFiles(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	defID := golemfile.ID("file:///def.go")
	testID := golemfile.ID("file:///use_test.go")

	server.db.SetFile(defID, 1, []byte(`package sample

type Thing struct{}
`))
	server.db.SetFile(testID, 1, []byte(`package sample

func TestUse() {
	Thing{}
}
`))

	got, err := server.definition(context.Background(), testID, position{Line: 3, Character: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("definition returned nil")
	}
	if got.URI != string(defID) {
		t.Fatalf("definition URI = %q, want %q", got.URI, defID)
	}
}

func TestExternalTestVariantDoesNotIncludeRegularPackageFiles(t *testing.T) {
	server := NewServer(nil, io.Discard, log.New(io.Discard, "", 0))
	defID := golemfile.ID("file:///def.go")
	testID := golemfile.ID("file:///use_test.go")

	server.db.SetFile(defID, 1, []byte(`package sample

type Thing struct{}
`))
	server.db.SetFile(testID, 1, []byte(`package sample_test

func TestUse() {
	Thing{}
}
`))

	got, err := server.definition(context.Background(), testID, position{Line: 3, Character: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("external test resolved regular package declaration: %+v", got)
	}
}
