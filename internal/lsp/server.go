package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/bbw9n/golem/internal/db"
	golemfile "github.com/bbw9n/golem/internal/file"
	"github.com/bbw9n/golem/internal/parse"
	"github.com/bbw9n/golem/internal/semantic"
	"github.com/bbw9n/golem/internal/workspace"
)

const textDocumentSyncKindFull = 1

// Server is a minimal JSON-RPC 2.0 LSP server.
type Server struct {
	in     *bufio.Reader
	out    io.Writer
	logger *log.Logger

	writeMu sync.Mutex

	configMu sync.RWMutex
	build    workspace.BuildConfig
	roots    []string

	openMu sync.RWMutex
	open   map[golemfile.ID]bool

	db *db.DB
}

func NewServer(in io.Reader, out io.Writer, logger *log.Logger) *Server {
	return &Server{
		in:     bufio.NewReader(in),
		out:    out,
		logger: logger,
		build:  workspace.DefaultBuildConfig(),
		open:   make(map[golemfile.ID]bool),
		db:     db.New(),
	}
}

func (s *Server) Run() error {
	ctx := db.WithRecorder(context.Background())
	for {
		message, err := readMessage(s.in)
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}

		var req requestMessage
		if err := json.Unmarshal(message, &req); err != nil {
			s.logger.Printf("invalid json-rpc message: %v", err)
			continue
		}

		if len(req.ID) == 0 {
			if err := s.handleNotification(ctx, req); err != nil {
				s.logger.Printf("notification %s failed: %v", req.Method, err)
			}
			continue
		}

		result, responseErr := s.handleRequest(ctx, req)
		if err := s.writeResponse(req.ID, result, responseErr); err != nil {
			return err
		}
	}
}

func (s *Server) handleRequest(ctx context.Context, req requestMessage) (any, *responseError) {
	switch req.Method {
	case "initialize":
		var params initializeParams
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &params); err != nil {
				return nil, invalidParams(err)
			}
			if len(params.InitializationOptions) > 0 {
				build, err := workspace.ParseBuildConfigOptions(params.InitializationOptions, s.currentBuildConfig())
				if err != nil {
					return nil, invalidParams(err)
				}
				s.setBuildConfig(build)
			}
			s.setWorkspaceRoots(params.workspaceRoots())
		}
		return initializeResult{
			Capabilities: serverCapabilities{
				TextDocumentSync:        textDocumentSyncKindFull,
				DocumentSymbolProvider:  true,
				DefinitionProvider:      true,
				HoverProvider:           true,
				CompletionProvider:      completionOptions{},
				WorkspaceSymbolProvider: true,
			},
			ServerInfo: serverInfo{
				Name:    "golem-ls",
				Version: "0.1.0",
			},
		}, nil
	case "shutdown":
		return nil, nil
	case "textDocument/documentSymbol":
		var params documentSymbolParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, invalidParams(err)
		}
		symbols, err := s.documentSymbols(ctx, golemfile.ID(params.TextDocument.URI))
		if err != nil {
			return nil, internalError(err)
		}
		return symbols, nil
	case "workspace/symbol":
		var params workspaceSymbolParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, invalidParams(err)
		}
		symbols, err := s.workspaceSymbols(ctx, params.Query)
		if err != nil {
			return nil, internalError(err)
		}
		return symbols, nil
	case "textDocument/definition":
		var params textDocumentPositionParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, invalidParams(err)
		}
		loc, err := s.definition(ctx, golemfile.ID(params.TextDocument.URI), params.Position)
		if err != nil {
			return nil, internalError(err)
		}
		return loc, nil
	case "textDocument/hover":
		var params textDocumentPositionParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, invalidParams(err)
		}
		hover, err := s.hover(ctx, golemfile.ID(params.TextDocument.URI), params.Position)
		if err != nil {
			return nil, internalError(err)
		}
		return hover, nil
	case "textDocument/completion":
		var params textDocumentPositionParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, invalidParams(err)
		}
		items, err := s.completion(ctx, golemfile.ID(params.TextDocument.URI), params.Position)
		if err != nil {
			return nil, internalError(err)
		}
		return items, nil
	default:
		return nil, &responseError{Code: -32601, Message: "method not found: " + req.Method}
	}
}

func (s *Server) handleNotification(ctx context.Context, req requestMessage) error {
	switch req.Method {
	case "initialized", "exit":
		return nil
	case "textDocument/didOpen":
		var params didOpenTextDocumentParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return err
		}
		s.setOpen(golemfile.ID(params.TextDocument.URI), true)
		s.db.SetFile(
			golemfile.ID(params.TextDocument.URI),
			params.TextDocument.Version,
			[]byte(params.TextDocument.Text),
		)
		return s.publishDiagnostics(ctx, golemfile.ID(params.TextDocument.URI))
	case "textDocument/didChange":
		var params didChangeTextDocumentParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return err
		}
		if len(params.ContentChanges) == 0 {
			return nil
		}
		latest := params.ContentChanges[len(params.ContentChanges)-1]
		s.setOpen(golemfile.ID(params.TextDocument.URI), true)
		s.db.SetFile(
			golemfile.ID(params.TextDocument.URI),
			params.TextDocument.Version,
			[]byte(latest.Text),
		)
		return s.publishDiagnostics(ctx, golemfile.ID(params.TextDocument.URI))
	case "textDocument/didClose":
		var params didCloseTextDocumentParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return err
		}
		id := golemfile.ID(params.TextDocument.URI)
		s.setOpen(id, false)
		if content, ok, err := readDiskFile(id); err != nil {
			return err
		} else if ok {
			s.db.SetFile(id, 0, content)
		} else {
			s.db.DeleteFile(id)
		}
		return s.publishDiagnostics(ctx, id)
	}
	return nil
}

func (p initializeParams) workspaceRoots() []string {
	seen := make(map[string]bool)
	var roots []string
	add := func(uri string) {
		if uri == "" || seen[uri] {
			return
		}
		seen[uri] = true
		roots = append(roots, uri)
	}
	for _, folder := range p.WorkspaceFolders {
		add(folder.URI)
	}
	add(p.RootURI)
	return roots
}

func (s *Server) documentSymbols(ctx context.Context, id golemfile.ID) ([]documentSymbol, error) {
	decls, err := s.declarations(ctx, id)
	if err != nil {
		return nil, err
	}

	symbols := make([]documentSymbol, 0, len(decls))
	for _, decl := range decls {
		symbols = append(symbols, documentSymbol{
			Name:           decl.Name,
			Detail:         decl.Detail,
			Kind:           symbolKindForDecl(decl.Kind),
			Range:          fromParseRange(decl.Range),
			SelectionRange: fromParseRange(decl.SelectionRange),
		})
	}
	return symbols, nil
}

func (s *Server) publishDiagnostics(ctx context.Context, id golemfile.ID) error {
	diagnostics, err := s.parseDiagnostics(ctx, id)
	if err != nil {
		return err
	}
	typeDiagnostics, err := s.typeDiagnostics(ctx, id)
	if err != nil {
		return err
	}
	diagnostics = append(diagnostics, typeDiagnostics...)
	items := make([]diagnostic, 0, len(diagnostics))
	for _, diag := range diagnostics {
		items = append(items, diagnostic{
			Range:    fromParseRange(diag.Range),
			Severity: diagnosticSeverityError,
			Source:   "golem",
			Message:  diag.Message,
		})
	}
	return s.writeNotification("textDocument/publishDiagnostics", publishDiagnosticsParams{
		URI:         string(id),
		Diagnostics: items,
	})
}

func (s *Server) workspaceSymbols(ctx context.Context, query string) ([]symbolInformation, error) {
	if err := s.scanWorkspaceRoots(); err != nil {
		return nil, err
	}

	needle := strings.ToLower(query)
	var symbols []symbolInformation
	for _, id := range s.db.FileIDs(ctx) {
		include, err := s.fileIncluded(ctx, id)
		if err != nil {
			return nil, err
		}
		if !include {
			continue
		}
		decls, err := s.declarations(ctx, id)
		if err != nil {
			return nil, err
		}
		for _, decl := range decls {
			if needle != "" && !strings.Contains(strings.ToLower(decl.Name), needle) {
				continue
			}
			symbols = append(symbols, symbolInformation{
				Name: decl.Name,
				Kind: symbolKindForDecl(decl.Kind),
				Location: location{
					URI:   decl.URI,
					Range: fromParseRange(decl.SelectionRange),
				},
			})
		}
	}
	return symbols, nil
}

func (s *Server) definition(ctx context.Context, id golemfile.ID, pos position) (*location, error) {
	key := db.QueryKey{Kind: "lsp.definition", Key: positionKey(id, pos) + "|" + s.currentBuildConfig().String()}
	return db.Get(ctx, s.db, key, func(ctx context.Context) (*location, error) {
		name, err := s.identifierAt(ctx, id, pos)
		if err != nil || name == "" {
			return nil, err
		}

		decls, err := s.packageDeclarations(ctx, id)
		if err != nil {
			return nil, err
		}
		for _, decl := range decls {
			if decl.Name == name {
				return &location{
					URI:   decl.URI,
					Range: fromParseRange(decl.SelectionRange),
				}, nil
			}
		}
		return nil, nil
	})
}

func (s *Server) completion(ctx context.Context, id golemfile.ID, pos position) (completionList, error) {
	key := db.QueryKey{Kind: "lsp.completion", Key: positionKey(id, pos) + "|" + s.currentBuildConfig().String()}
	return db.Get(ctx, s.db, key, func(ctx context.Context) (completionList, error) {
		completionCtx, err := s.completionContext(ctx, id, pos)
		if err != nil {
			return completionList{}, err
		}
		if completionCtx.Selector {
			items, err := s.importCompletionItems(ctx, id, completionCtx.Qualifier, completionCtx.Prefix)
			if err != nil {
				return completionList{}, err
			}
			return completionList{Items: items}, nil
		}
		if completionCtx.ImportPath {
			items, err := s.importPathCompletionItems(ctx, id, completionCtx.Prefix)
			if err != nil {
				return completionList{}, err
			}
			return completionList{Items: items}, nil
		}
		decls, err := s.packageDeclarations(ctx, id)
		if err != nil {
			return completionList{}, err
		}
		semanticDetails, err := s.packageCompletionDetails(ctx, id)
		if err != nil {
			return completionList{}, err
		}

		seen := make(map[string]bool)
		items := make([]completionItem, 0, len(decls))
		for _, decl := range decls {
			if decl.Name == "" || seen[decl.Name] {
				continue
			}
			if completionCtx.Prefix != "" && !strings.HasPrefix(decl.Name, completionCtx.Prefix) {
				continue
			}
			seen[decl.Name] = true
			kind := completionKindForDecl(decl.Kind)
			detail := string(decl.Kind)
			if symbol, ok := semanticDetails[decl.Name]; ok {
				kind = completionKindForSemanticKind(symbol.Kind)
				detail = symbol.Detail
			}
			items = append(items, completionItem{
				Label:    decl.Name,
				Kind:     kind,
				Detail:   detail,
				SortText: completionSortText(kind, decl.Name),
			})
		}
		return completionList{Items: items}, nil
	})
}

func (s *Server) packageCompletionDetails(ctx context.Context, id golemfile.ID) (map[string]semantic.ImportedSymbol, error) {
	key := db.QueryKey{Kind: "semantic.packageCompletionDetails", Key: string(id) + "|" + s.currentBuildConfig().String()}
	return db.Get(ctx, s.db, key, func(ctx context.Context) (map[string]semantic.ImportedSymbol, error) {
		files, err := s.semanticPackageFiles(ctx, id)
		if err != nil {
			return nil, err
		}
		symbols, err := semantic.PackageSymbols(ctx, files, string(id))
		if err != nil {
			return nil, err
		}
		byName := make(map[string]semantic.ImportedSymbol, len(symbols))
		for _, symbol := range symbols {
			byName[symbol.Name] = symbol
		}
		return byName, nil
	})
}

func (s *Server) importCompletionItems(ctx context.Context, id golemfile.ID, qualifier, prefix string) ([]completionItem, error) {
	surface, err := s.directImportExportSurface(ctx, id, qualifier)
	if err != nil {
		return nil, err
	}
	items := make([]completionItem, 0, len(surface.Symbols))
	for _, symbol := range surface.Symbols {
		if prefix != "" && !strings.HasPrefix(symbol.Name, prefix) {
			continue
		}
		items = append(items, completionItem{
			Label:    symbol.Name,
			Kind:     completionKindForSemanticKind(symbol.Kind),
			Detail:   symbol.Detail,
			SortText: completionSortText(completionKindForSemanticKind(symbol.Kind), symbol.Name),
		})
	}
	return items, nil
}

func (s *Server) importPathCompletionItems(ctx context.Context, id golemfile.ID, prefix string) ([]completionItem, error) {
	key := db.QueryKey{Kind: "semantic.standardImportPaths", Key: "goroot"}
	paths, err := db.Get(ctx, s.db, key, func(ctx context.Context) ([]string, error) {
		return semantic.StandardImportPaths(ctx)
	})
	if err != nil {
		return nil, err
	}
	localPaths, err := s.moduleImportPaths(ctx, id)
	if err != nil {
		return nil, err
	}
	items := make([]completionItem, 0, len(paths)+len(localPaths))
	seen := make(map[string]bool)
	for _, path := range paths {
		if prefix != "" && !strings.HasPrefix(path, prefix) {
			continue
		}
		seen[path] = true
		items = append(items, completionItem{
			Label:    path,
			Kind:     completionItemKindModule,
			Detail:   "standard library",
			SortText: completionSortText(completionItemKindModule, path),
		})
	}
	for _, path := range localPaths {
		if seen[path] || (prefix != "" && !strings.HasPrefix(path, prefix)) {
			continue
		}
		seen[path] = true
		items = append(items, completionItem{
			Label:    path,
			Kind:     completionItemKindModule,
			Detail:   "module package",
			SortText: completionSortText(completionItemKindModule, path),
		})
	}
	return items, nil
}

func (s *Server) moduleImportPaths(ctx context.Context, id golemfile.ID) ([]string, error) {
	root, ok := workspace.NearestModuleRoot(id)
	if !ok {
		return nil, nil
	}
	key := db.QueryKey{Kind: "workspace.moduleImportPaths", Key: root}
	return db.Get(ctx, s.db, key, func(ctx context.Context) ([]string, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return workspace.ModuleImportPaths(root)
	})
}

func (s *Server) directImportExportSurface(ctx context.Context, id golemfile.ID, qualifier string) (semantic.ExportSurface, error) {
	importPath, err := s.directImportPath(ctx, id, qualifier)
	if err != nil || importPath == "" {
		return semantic.ExportSurface{}, err
	}
	return s.exportSurfaceForImportPath(ctx, importPath)
}

func (s *Server) directImportPath(ctx context.Context, id golemfile.ID, qualifier string) (string, error) {
	key := db.QueryKey{Kind: "semantic.directImportPath", Key: string(id) + "|" + qualifier}
	return db.Get(ctx, s.db, key, func(ctx context.Context) (string, error) {
		content, ok := s.db.FileContent(ctx, id)
		if !ok {
			return "", nil
		}
		return semantic.DirectImportPath(ctx, semantic.File{
			URI:     string(id),
			Content: content,
		}, qualifier)
	})
}

func (s *Server) exportSurfaceForImportPath(ctx context.Context, importPath string) (semantic.ExportSurface, error) {
	key := db.QueryKey{Kind: "semantic.exportSurfaceForImportPath", Key: importPath}
	return db.Get(ctx, s.db, key, func(ctx context.Context) (semantic.ExportSurface, error) {
		return semantic.ExportSurfaceForImportPath(ctx, importPath)
	})
}

func (s *Server) hover(ctx context.Context, id golemfile.ID, pos position) (*hover, error) {
	key := db.QueryKey{Kind: "lsp.hover", Key: positionKey(id, pos) + "|" + s.currentBuildConfig().String()}
	return db.Get(ctx, s.db, key, func(ctx context.Context) (*hover, error) {
		files, err := s.semanticPackageFiles(ctx, id)
		if err != nil {
			return nil, err
		}
		info, err := semantic.HoverAt(ctx, files, string(id), parse.Position{
			Line:   pos.Line + 1,
			Column: pos.Character + 1,
		})
		if err != nil || info == nil {
			return nil, err
		}
		return &hover{
			Contents: markupContent{
				Kind:  "plaintext",
				Value: info.Text,
			},
			Range: fromParseRange(info.Range),
		}, nil
	})
}

func (s *Server) packageDeclarations(ctx context.Context, id golemfile.ID) ([]parse.Decl, error) {
	info, err := s.packageInfo(ctx, id)
	if err != nil || info.ID() == "" {
		return nil, err
	}

	key := db.QueryKey{Kind: "package.decls", Key: info.ID()}
	return db.Get(ctx, s.db, key, func(ctx context.Context) ([]parse.Decl, error) {
		files, err := s.packageFiles(ctx, info)
		if err != nil {
			return nil, err
		}
		var decls []parse.Decl
		for _, fileID := range files {
			fileDecls, err := s.declarations(ctx, fileID)
			if err != nil {
				return nil, err
			}
			decls = append(decls, fileDecls...)
		}
		return decls, nil
	})
}

func (s *Server) semanticPackageFiles(ctx context.Context, id golemfile.ID) ([]semantic.File, error) {
	info, err := s.packageInfo(ctx, id)
	if err != nil || info.ID() == "" {
		return nil, err
	}
	fileIDs, err := s.packageFiles(ctx, info)
	if err != nil {
		return nil, err
	}
	files := make([]semantic.File, 0, len(fileIDs))
	for _, fileID := range fileIDs {
		content, ok := s.db.FileContent(ctx, fileID)
		if !ok {
			continue
		}
		files = append(files, semantic.File{
			URI:     string(fileID),
			Content: content,
		})
	}
	return files, nil
}

func (s *Server) packageFiles(ctx context.Context, target workspace.PackageInfo) ([]golemfile.ID, error) {
	if err := s.scanPackageDir(target.Dir); err != nil {
		return nil, err
	}

	key := db.QueryKey{Kind: "package.files", Key: target.ID()}
	return db.Get(ctx, s.db, key, func(ctx context.Context) ([]golemfile.ID, error) {
		var files []golemfile.ID
		for _, id := range s.db.FileIDs(ctx) {
			candidate, err := s.packageInfo(ctx, id)
			if err != nil {
				return nil, err
			}
			include, err := s.fileIncluded(ctx, id)
			if err != nil {
				return nil, err
			}
			if workspace.PackageVariantIncludes(target, candidate) && include {
				files = append(files, id)
			}
		}
		return files, nil
	})
}

func (s *Server) scanPackageDir(dirURI string) error {
	files, err := workspace.ScanPackageDir(dirURI)
	if err != nil {
		return err
	}
	seen := make(map[golemfile.ID]bool, len(files))
	for _, file := range files {
		seen[file.ID] = true
		if s.isOpen(file.ID) {
			continue
		}
		s.db.SetFile(file.ID, 0, file.Content)
	}
	for _, id := range s.db.FileIDs(context.Background()) {
		if s.isOpen(id) || workspace.FileDir(id) != dirURI || seen[id] {
			continue
		}
		if snapshot, ok := s.db.File(id); ok && snapshot.Version != 0 {
			continue
		}
		if _, ok := workspace.LocalPath(id); ok {
			s.db.DeleteFile(id)
		}
	}
	return nil
}

func (s *Server) scanWorkspaceRoots() error {
	for _, root := range s.currentWorkspaceRoots() {
		files, err := workspace.ScanWorkspace(root)
		if err != nil {
			return err
		}
		for _, file := range files {
			if s.isOpen(file.ID) {
				continue
			}
			s.db.SetFile(file.ID, 0, file.Content)
		}
	}
	return nil
}

func (s *Server) fileIncluded(ctx context.Context, id golemfile.ID) (bool, error) {
	build := s.currentBuildConfig()
	key := db.QueryKey{Kind: "workspace.fileIncluded", Key: string(id) + "|" + build.String()}
	return db.Get(ctx, s.db, key, func(ctx context.Context) (bool, error) {
		expressions, err := s.buildConstraints(ctx, id)
		if err != nil {
			return false, err
		}
		return build.FileIncluded(id, expressions)
	})
}

func (s *Server) buildConstraints(ctx context.Context, id golemfile.ID) ([]string, error) {
	key := db.QueryKey{Kind: "parse.buildConstraints", Key: string(id)}
	return db.Get(ctx, s.db, key, func(ctx context.Context) ([]string, error) {
		content, ok := s.db.FileContent(ctx, id)
		if !ok {
			return nil, nil
		}
		return parse.BuildConstraints(ctx, content)
	})
}

func (s *Server) packageID(ctx context.Context, id golemfile.ID) (string, error) {
	info, err := s.packageInfo(ctx, id)
	if err != nil {
		return "", err
	}
	return info.ID(), nil
}

func (s *Server) packageInfo(ctx context.Context, id golemfile.ID) (workspace.PackageInfo, error) {
	key := db.QueryKey{Kind: "package.id", Key: string(id) + "|" + s.currentBuildConfig().String()}
	return db.Get(ctx, s.db, key, func(ctx context.Context) (workspace.PackageInfo, error) {
		name, err := s.packageName(ctx, id)
		if err != nil || name == "" {
			return workspace.PackageInfo{}, err
		}
		buildConfig, err := s.buildConfig(ctx)
		if err != nil {
			return workspace.PackageInfo{}, err
		}
		info := workspace.NewPackageInfo(id, name, s.currentBuildConfig())
		info.BuildConfig = buildConfig
		return info, nil
	})
}

func (s *Server) buildConfig(ctx context.Context) (string, error) {
	build := s.currentBuildConfig()
	key := db.QueryKey{Kind: "workspace.buildConfig", Key: build.String()}
	return db.Get(ctx, s.db, key, func(context.Context) (string, error) {
		return build.String(), nil
	})
}

func (s *Server) currentBuildConfig() workspace.BuildConfig {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	return s.build
}

func (s *Server) setBuildConfig(build workspace.BuildConfig) {
	s.configMu.Lock()
	defer s.configMu.Unlock()
	s.build = build.Normalized()
}

func (s *Server) setWorkspaceRoots(roots []string) {
	s.configMu.Lock()
	defer s.configMu.Unlock()
	s.roots = append([]string(nil), roots...)
}

func (s *Server) currentWorkspaceRoots() []string {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	return append([]string(nil), s.roots...)
}

func (s *Server) setOpen(id golemfile.ID, open bool) {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	if open {
		s.open[id] = true
		return
	}
	delete(s.open, id)
}

func (s *Server) isOpen(id golemfile.ID) bool {
	s.openMu.RLock()
	defer s.openMu.RUnlock()
	return s.open[id]
}

func (s *Server) packageName(ctx context.Context, id golemfile.ID) (string, error) {
	key := db.QueryKey{Kind: "parse.packageName", Key: string(id)}
	return db.Get(ctx, s.db, key, func(ctx context.Context) (string, error) {
		content, ok := s.db.FileContent(ctx, id)
		if !ok {
			return "", nil
		}
		return parse.PackageName(ctx, string(id), content)
	})
}

func (s *Server) declarations(ctx context.Context, id golemfile.ID) ([]parse.Decl, error) {
	key := db.QueryKey{Kind: "parse.decls", Key: string(id)}
	return db.Get(ctx, s.db, key, func(ctx context.Context) ([]parse.Decl, error) {
		content, ok := s.db.FileContent(ctx, id)
		if !ok {
			return nil, nil
		}
		return parse.Declarations(ctx, string(id), content)
	})
}

func (s *Server) parseDiagnostics(ctx context.Context, id golemfile.ID) ([]parse.Diagnostic, error) {
	key := db.QueryKey{Kind: "parse.diagnostics", Key: string(id)}
	return db.Get(ctx, s.db, key, func(ctx context.Context) ([]parse.Diagnostic, error) {
		content, ok := s.db.FileContent(ctx, id)
		if !ok {
			return nil, nil
		}
		return parse.SyntaxDiagnostics(ctx, string(id), content)
	})
}

func (s *Server) typeDiagnostics(ctx context.Context, id golemfile.ID) ([]parse.Diagnostic, error) {
	key := db.QueryKey{Kind: "semantic.typeDiagnostics", Key: string(id) + "|" + s.currentBuildConfig().String()}
	return db.Get(ctx, s.db, key, func(ctx context.Context) ([]parse.Diagnostic, error) {
		files, err := s.semanticPackageFiles(ctx, id)
		if err != nil {
			return nil, err
		}
		return semantic.TypeDiagnostics(ctx, files, string(id))
	})
}

func (s *Server) identifierAt(ctx context.Context, id golemfile.ID, pos position) (string, error) {
	key := db.QueryKey{Kind: "parse.identifierAt", Key: positionKey(id, pos)}
	return db.Get(ctx, s.db, key, func(ctx context.Context) (string, error) {
		content, ok := s.db.FileContent(ctx, id)
		if !ok {
			return "", nil
		}
		return parse.IdentifierAt(ctx, string(id), content, parse.Position{
			Line:   pos.Line + 1,
			Column: pos.Character + 1,
		})
	})
}

type completionContext struct {
	Prefix     string
	Selector   bool
	Qualifier  string
	ImportPath bool
}

func (s *Server) completionContext(ctx context.Context, id golemfile.ID, pos position) (completionContext, error) {
	key := db.QueryKey{Kind: "parse.completionContext", Key: positionKey(id, pos)}
	return db.Get(ctx, s.db, key, func(ctx context.Context) (completionContext, error) {
		content, ok := s.db.FileContent(ctx, id)
		if !ok {
			return completionContext{}, nil
		}
		return completionContextAt(content, pos), nil
	})
}

func positionKey(id golemfile.ID, pos position) string {
	return fmt.Sprintf("%s:%d:%d", id, pos.Line, pos.Character)
}

func symbolKindForDecl(kind parse.DeclKind) symbolKind {
	switch kind {
	case parse.DeclFunc:
		return symbolKindFunction
	case parse.DeclMethod:
		return symbolKindMethod
	case parse.DeclType:
		return symbolKindStruct
	case parse.DeclConst:
		return symbolKindConstant
	case parse.DeclVar:
		return symbolKindVariable
	default:
		return symbolKindVariable
	}
}

func completionKindForDecl(kind parse.DeclKind) completionItemKind {
	switch kind {
	case parse.DeclFunc:
		return completionItemKindFunction
	case parse.DeclMethod:
		return completionItemKindMethod
	case parse.DeclType:
		return completionItemKindStruct
	case parse.DeclConst:
		return completionItemKindConstant
	case parse.DeclVar:
		return completionItemKindVariable
	default:
		return completionItemKindText
	}
}

func completionKindForSemanticKind(kind string) completionItemKind {
	switch kind {
	case "func":
		return completionItemKindFunction
	case "type":
		return completionItemKindStruct
	case "const":
		return completionItemKindConstant
	case "var":
		return completionItemKindVariable
	default:
		return completionItemKindText
	}
}

func completionSortText(kind completionItemKind, label string) string {
	rank := "5"
	switch kind {
	case completionItemKindFunction, completionItemKindMethod:
		rank = "1"
	case completionItemKindStruct, completionItemKindInterface, completionItemKindTypeParam:
		rank = "2"
	case completionItemKindConstant:
		rank = "3"
	case completionItemKindVariable:
		rank = "4"
	case completionItemKindModule:
		rank = "6"
	}
	return rank + "_" + label
}

func completionContextAt(content []byte, pos position) completionContext {
	lineStart := 0
	currentLine := 0
	for i, b := range content {
		if currentLine == pos.Line {
			break
		}
		if b == '\n' {
			currentLine++
			lineStart = i + 1
		}
	}
	if currentLine != pos.Line {
		return completionContext{}
	}

	lineEnd := len(content)
	if next := bytes.IndexByte(content[lineStart:], '\n'); next >= 0 {
		lineEnd = lineStart + next
	}
	cursor := min(lineStart+pos.Character, lineEnd)
	if prefix, ok := importPathPrefix(content[lineStart:lineEnd], cursor-lineStart); ok {
		return completionContext{Prefix: prefix, ImportPath: true}
	}

	start := cursor
	for start > lineStart {
		r := content[start-1]
		if isIdentifierByte(r) {
			start--
			continue
		}
		break
	}
	prefix := string(content[start:cursor])
	if start <= lineStart || content[start-1] != '.' {
		return completionContext{Prefix: prefix}
	}
	qualifierEnd := start - 1
	qualifierStart := qualifierEnd
	for qualifierStart > lineStart {
		r := content[qualifierStart-1]
		if isIdentifierByte(r) {
			qualifierStart--
			continue
		}
		break
	}
	if qualifierStart == qualifierEnd {
		return completionContext{Prefix: prefix}
	}
	return completionContext{
		Prefix:    prefix,
		Selector:  true,
		Qualifier: string(content[qualifierStart:qualifierEnd]),
	}
}

func isIdentifierByte(r byte) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

func importPathPrefix(line []byte, cursor int) (string, bool) {
	if cursor < 0 || cursor > len(line) {
		return "", false
	}
	before := line[:cursor]
	start := bytes.LastIndexAny(before, "\"`")
	if start < 0 {
		return "", false
	}
	quote := before[start]
	if quote != '"' && quote != '`' {
		return "", false
	}
	if bytes.Contains(before[start+1:], []byte{quote}) {
		return "", false
	}
	after := line[cursor:]
	if end := bytes.IndexByte(after, quote); end < 0 {
		return "", false
	}
	prefix := string(before[start+1:])
	left := strings.TrimSpace(string(before[:start]))
	if left == "" || left == "import" || strings.HasSuffix(left, "(") || strings.HasPrefix(left, "import ") {
		return prefix, true
	}
	return "", false
}

func readDiskFile(id golemfile.ID) ([]byte, bool, error) {
	filename, ok := workspace.LocalPath(id)
	if !ok {
		return nil, false, nil
	}
	content, err := os.ReadFile(filename)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return content, true, nil
}

func fromParseRange(r parse.Range) lspRange {
	return lspRange{
		Start: position{Line: max(0, r.Start.Line-1), Character: max(0, r.Start.Column-1)},
		End:   position{Line: max(0, r.End.Line-1), Character: max(0, r.End.Column-1)},
	}
}

func readMessage(reader *bufio.Reader) ([]byte, error) {
	contentLength := -1
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("malformed header %q", line)
		}
		if strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				return nil, fmt.Errorf("invalid Content-Length: %w", err)
			}
			contentLength = n
		}
	}
	if contentLength < 0 {
		return nil, fmt.Errorf("missing Content-Length header")
	}
	message := make([]byte, contentLength)
	if _, err := io.ReadFull(reader, message); err != nil {
		return nil, err
	}
	return message, nil
}

func (s *Server) writeResponse(id json.RawMessage, result any, responseErr *responseError) error {
	response := responseMessage{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
		Error:   responseErr,
	}
	payload, err := json.Marshal(response)
	if err != nil {
		return err
	}
	var framed bytes.Buffer
	fmt.Fprintf(&framed, "Content-Length: %d\r\n\r\n", len(payload))
	framed.Write(payload)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = s.out.Write(framed.Bytes())
	return err
}

func (s *Server) writeNotification(method string, params any) error {
	notification := notificationMessage{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	payload, err := json.Marshal(notification)
	if err != nil {
		return err
	}
	var framed bytes.Buffer
	fmt.Fprintf(&framed, "Content-Length: %d\r\n\r\n", len(payload))
	framed.Write(payload)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = s.out.Write(framed.Bytes())
	return err
}

func invalidParams(err error) *responseError {
	return &responseError{Code: -32602, Message: err.Error()}
}

func internalError(err error) *responseError {
	return &responseError{Code: -32603, Message: err.Error()}
}
