package lsp

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"

	"github.com/bbw9n/golem/internal/db"
	golemfile "github.com/bbw9n/golem/internal/file"
	"github.com/bbw9n/golem/internal/workspace"
)

type Position = position
type Location = location
type Hover = hover
type CompletionList = completionList
type WorkspaceEdit = workspaceEdit
type DocumentSymbol = documentSymbol
type SymbolInformation = symbolInformation
type Diagnostic = diagnostic

// NewQueryServer creates a server configured for direct, non-JSON-RPC query use.
func NewQueryServer(logger *log.Logger) *Server {
	return NewServer(nil, io.Discard, logger)
}

// SetWorkspaceRootPaths configures workspace roots from local filesystem paths.
func (s *Server) SetWorkspaceRootPaths(paths []string) error {
	roots := make([]string, 0, len(paths))
	for _, path := range paths {
		if path == "" {
			continue
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		roots = append(roots, workspace.FileURI(abs))
	}
	s.setWorkspaceRoots(roots)
	return nil
}

// LoadFile reads a local Go file into the query database and returns its file URI.
func (s *Server) LoadFile(filename string) (string, error) {
	abs, err := filepath.Abs(filename)
	if err != nil {
		return "", err
	}
	content, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	id := golemfile.ID(workspace.FileURI(abs))
	s.db.SetFile(id, 0, content)
	return string(id), nil
}

func (s *Server) QueryDefinition(ctx context.Context, filename string, pos Position) (*Location, error) {
	id, err := s.loadQueryFile(filename)
	if err != nil {
		return nil, err
	}
	return s.definition(ctx, id, pos)
}

func (s *Server) QueryReferences(ctx context.Context, filename string, pos Position, includeDeclaration bool) ([]Location, error) {
	id, err := s.loadQueryFile(filename)
	if err != nil {
		return nil, err
	}
	return s.references(ctx, id, pos, includeDeclaration)
}

func (s *Server) QueryRename(ctx context.Context, filename string, pos Position, newName string) (WorkspaceEdit, error) {
	id, err := s.loadQueryFile(filename)
	if err != nil {
		return WorkspaceEdit{}, err
	}
	return s.rename(ctx, id, pos, newName)
}

func (s *Server) QueryHover(ctx context.Context, filename string, pos Position) (*Hover, error) {
	id, err := s.loadQueryFile(filename)
	if err != nil {
		return nil, err
	}
	return s.hover(ctx, id, pos)
}

func (s *Server) QueryCompletion(ctx context.Context, filename string, pos Position) (CompletionList, error) {
	id, err := s.loadQueryFile(filename)
	if err != nil {
		return CompletionList{}, err
	}
	return s.completion(ctx, id, pos)
}

func (s *Server) QueryDocumentSymbols(ctx context.Context, filename string) ([]DocumentSymbol, error) {
	id, err := s.loadQueryFile(filename)
	if err != nil {
		return nil, err
	}
	return s.documentSymbols(ctx, id)
}

func (s *Server) QueryDiagnostics(ctx context.Context, filename string) ([]Diagnostic, error) {
	id, err := s.loadQueryFile(filename)
	if err != nil {
		return nil, err
	}
	parseDiagnostics, err := s.parseDiagnostics(ctx, id)
	if err != nil {
		return nil, err
	}
	typeDiagnostics, err := s.typeDiagnostics(ctx, id)
	if err != nil {
		return nil, err
	}
	all := append(parseDiagnostics, typeDiagnostics...)
	diagnostics := make([]Diagnostic, 0, len(all))
	for _, item := range all {
		diagnostics = append(diagnostics, Diagnostic{
			Range:    fromParseRange(item.Range),
			Severity: diagnosticSeverityError,
			Source:   "golem",
			Message:  item.Message,
		})
	}
	return diagnostics, nil
}

func (s *Server) QueryWorkspaceSymbols(ctx context.Context, query string) ([]SymbolInformation, error) {
	return s.workspaceSymbols(ctx, query)
}

func (s *Server) QueryStats() map[db.QueryKey]db.QueryStats {
	return s.db.QueryStats()
}

func (s *Server) loadQueryFile(filename string) (golemfile.ID, error) {
	uri, err := s.LoadFile(filename)
	if err != nil {
		return "", err
	}
	return golemfile.ID(uri), nil
}
