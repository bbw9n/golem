package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bbw9n/golem/internal/cache"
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
	debug    bool

	openMu sync.RWMutex
	open   map[golemfile.ID]bool

	db                 *db.DB
	exportSurfaceCache cache.ExportSurfaceCache
}

func NewServer(in io.Reader, out io.Writer, logger *log.Logger) *Server {
	return &Server{
		in:                 bufio.NewReader(in),
		out:                out,
		logger:             logger,
		build:              workspace.DefaultBuildConfig(),
		debug:              debugLoggingEnabled(os.Getenv("GOLEM_LSP_DEBUG")),
		open:               make(map[golemfile.ID]bool),
		db:                 db.New(),
		exportSurfaceCache: cache.DefaultExportSurfaceCache(),
	}
}

type debugTrace struct {
	enabled bool
	start   time.Time
	stats   map[db.QueryKey]db.QueryStats
}

func debugLoggingEnabled(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on", "debug":
		return true
	default:
		return false
	}
}

func (s *Server) beginDebugTrace() debugTrace {
	if s == nil || !s.debug || s.logger == nil {
		return debugTrace{}
	}
	return debugTrace{
		enabled: true,
		start:   time.Now(),
		stats:   s.db.QueryStats(),
	}
}

func (s *Server) logDebugTrace(kind, method string, id json.RawMessage, trace debugTrace, err any) {
	if !trace.enabled {
		return
	}

	status := "ok"
	if err != nil {
		status = "error"
	}
	s.logger.Printf(
		"debug lsp.%s method=%s id=%s status=%s duration=%s queries=%s",
		kind,
		method,
		debugRequestID(id),
		status,
		time.Since(trace.start),
		queryStatsDelta(trace.stats, s.db.QueryStats()),
	)
}

func debugRequestID(id json.RawMessage) string {
	if len(id) == 0 {
		return "-"
	}
	return strconv.Quote(string(id))
}

func queryStatsDelta(before, after map[db.QueryKey]db.QueryStats) string {
	var parts []string
	for key, next := range after {
		prev := before[key]
		hits := next.Hits - prev.Hits
		misses := next.Misses - prev.Misses
		coalesced := next.Coalesced - prev.Coalesced
		errors := next.Errors - prev.Errors
		compute := next.TotalCompute - prev.TotalCompute
		wait := next.TotalWait - prev.TotalWait
		if hits == 0 && misses == 0 && coalesced == 0 && errors == 0 && compute == 0 && wait == 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf(
			"%s{hit=%d miss=%d coal=%d err=%d compute=%s wait=%s}",
			key,
			hits,
			misses,
			coalesced,
			errors,
			compute,
			wait,
		))
	}
	if len(parts) == 0 {
		return "-"
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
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
			trace := s.beginDebugTrace()
			err := s.handleNotification(ctx, req)
			s.logDebugTrace("notification", req.Method, nil, trace, err)
			if err != nil {
				s.logger.Printf("notification %s failed: %v", req.Method, err)
			}
			continue
		}

		trace := s.beginDebugTrace()
		result, responseErr := s.handleRequest(ctx, req)
		s.logDebugTrace("request", req.Method, req.ID, trace, responseErr)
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
				ReferencesProvider:      true,
				RenameProvider:          true,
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
	case "textDocument/references":
		var params referenceParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, invalidParams(err)
		}
		locations, err := s.references(ctx, golemfile.ID(params.TextDocument.URI), params.Position, params.Context.IncludeDeclaration)
		if err != nil {
			return nil, internalError(err)
		}
		return locations, nil
	case "textDocument/rename":
		var params renameParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, invalidParams(err)
		}
		edit, err := s.rename(ctx, golemfile.ID(params.TextDocument.URI), params.Position, params.NewName)
		if err != nil {
			return nil, internalError(err)
		}
		return edit, nil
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
	case "workspace/didChangeWatchedFiles":
		var params didChangeWatchedFilesParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return err
		}
		return s.applyWatchedFileChanges(ctx, params.Changes)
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
		typed, err := s.typedDefinition(ctx, id, pos)
		if err != nil || typed != nil {
			return typed, err
		}
		return s.importedDefinition(ctx, id, pos, name)
	})
}

func (s *Server) typedDefinition(ctx context.Context, id golemfile.ID, pos position) (*location, error) {
	files, err := s.semanticPackageFiles(ctx, id)
	if err != nil {
		return nil, err
	}
	importer := s.newSourceImporter(ctx, id)
	selectorChain, selectorOK, err := s.selectorChainAt(ctx, id, pos)
	if err != nil {
		return nil, err
	}
	if selectorOK && len(selectorChain) >= 2 {
		def, err := semantic.SelectorDefinition(ctx, files, string(id), pos.Line+1, selectorChain[len(selectorChain)-1], importer)
		if err != nil || def != nil {
			return crossPackageDefinitionLocation(def, id), err
		}
	}

	def, err := semantic.DefinitionAt(ctx, files, string(id), parse.Position{
		Line:   pos.Line + 1,
		Column: pos.Character + 1,
	}, importer)
	if selectorOK {
		return crossPackageDefinitionLocation(def, id), err
	}
	return semanticDefinitionLocation(def), err
}

func semanticDefinitionLocation(def *semantic.Definition) *location {
	if def == nil {
		return nil
	}
	return &location{
		URI:   def.URI,
		Range: fromParseRange(def.Range),
	}
}

func crossPackageDefinitionLocation(def *semantic.Definition, current golemfile.ID) *location {
	if def == nil || def.URI == string(current) {
		return nil
	}
	return semanticDefinitionLocation(def)
}

func (s *Server) importedDefinition(ctx context.Context, id golemfile.ID, pos position, name string) (*location, error) {
	chain, ok, err := s.selectorChainAt(ctx, id, pos)
	if err != nil {
		return nil, err
	}
	if ok && len(chain) >= 2 {
		targetName := chain[len(chain)-1]
		receiver := ""
		if len(chain) >= 3 {
			receiver = chain[len(chain)-2]
		}
		if receiver == "" {
			if loc, err := s.inferredImportedReceiverDefinition(ctx, id, chain[0], targetName); err != nil || loc != nil {
				return loc, err
			}
		}
		return s.importedDefinitionByQualifier(ctx, id, chain[0], targetName, receiver)
	}

	qualifier, ok, err := s.selectorQualifierAt(ctx, id, pos)
	if err != nil || !ok {
		return nil, err
	}
	return s.importedDefinitionByQualifier(ctx, id, qualifier, name, "")
}

func (s *Server) importedDefinitionByQualifier(ctx context.Context, id golemfile.ID, qualifier, name, receiver string) (*location, error) {
	importPath, err := s.directImportPath(ctx, id, qualifier)
	if err != nil || importPath == "" {
		return nil, err
	}
	dirURI, ok, err := s.localImportPathDir(id, importPath)
	if err != nil {
		return nil, err
	}
	if !ok {
		dirURI, ok = workspace.StandardImportPathDir(importPath)
	}
	if !ok {
		dirURI, ok = s.vendorImportPathDir(id, importPath)
	}
	if !ok {
		dirURI, ok, err = s.dependencyImportPathDir(id, importPath)
		if err != nil {
			return nil, err
		}
	}
	if !ok {
		return nil, nil
	}
	decls, err := s.packageDirDeclarations(ctx, dirURI)
	if err != nil {
		return nil, err
	}
	for _, decl := range decls {
		if importedDeclMatches(decl, name, receiver) {
			return &location{
				URI:   decl.URI,
				Range: fromParseRange(decl.SelectionRange),
			}, nil
		}
	}
	return nil, nil
}

func importedDeclMatches(decl parse.Decl, name, receiver string) bool {
	if decl.Name != name {
		return false
	}
	if receiver == "" {
		return decl.Kind != parse.DeclMethod
	}
	return decl.Kind == parse.DeclMethod && decl.Receiver == receiver
}

func (s *Server) inferredImportedReceiverDefinition(ctx context.Context, id golemfile.ID, receiverName, methodName string) (*location, error) {
	qualifier, receiver, ok, err := s.importedReceiverType(ctx, id, receiverName)
	if err != nil || !ok {
		return nil, err
	}
	return s.importedDefinitionByQualifier(ctx, id, qualifier, methodName, receiver)
}

func (s *Server) importedReceiverType(ctx context.Context, id golemfile.ID, name string) (string, string, bool, error) {
	key := db.QueryKey{Kind: "semantic.importedReceiverType", Key: string(id) + "|" + name}
	result, err := db.Get(ctx, s.db, key, func(ctx context.Context) (importedReceiverTypeResult, error) {
		content, ok := s.db.FileContent(ctx, id)
		if !ok {
			return importedReceiverTypeResult{}, nil
		}
		qualifier, receiver, ok := importedReceiverTypeInFile(content, name)
		return importedReceiverTypeResult{Qualifier: qualifier, Receiver: receiver, OK: ok}, nil
	})
	return result.Qualifier, result.Receiver, result.OK, err
}

type importedReceiverTypeResult struct {
	Qualifier string
	Receiver  string
	OK        bool
}

func (s *Server) references(ctx context.Context, id golemfile.ID, pos position, includeDeclaration bool) ([]location, error) {
	key := db.QueryKey{Kind: "lsp.references", Key: positionKey(id, pos) + "|" + strconv.FormatBool(includeDeclaration) + "|" + s.currentBuildConfig().String()}
	return db.Get(ctx, s.db, key, func(ctx context.Context) ([]location, error) {
		files, err := s.semanticPackageFiles(ctx, id)
		if err != nil {
			return nil, err
		}
		refs, err := semantic.ReferencesAt(ctx, files, string(id), parse.Position{
			Line:   pos.Line + 1,
			Column: pos.Character + 1,
		}, includeDeclaration)
		if err != nil {
			return nil, err
		}
		locations := make([]location, 0, len(refs))
		for _, ref := range refs {
			locations = append(locations, location{
				URI:   ref.URI,
				Range: fromParseRange(ref.Range),
			})
		}
		return locations, nil
	})
}

func (s *Server) rename(ctx context.Context, id golemfile.ID, pos position, newName string) (workspaceEdit, error) {
	if !validRenameIdentifier(newName) {
		return workspaceEdit{}, fmt.Errorf("invalid rename identifier: %q", newName)
	}
	key := db.QueryKey{Kind: "lsp.rename", Key: positionKey(id, pos) + "|" + newName + "|" + s.currentBuildConfig().String()}
	return db.Get(ctx, s.db, key, func(ctx context.Context) (workspaceEdit, error) {
		locations, err := s.references(ctx, id, pos, true)
		if err != nil {
			return workspaceEdit{}, err
		}
		edit := workspaceEdit{Changes: make(map[string][]textEdit)}
		for _, loc := range locations {
			edit.Changes[loc.URI] = append(edit.Changes[loc.URI], textEdit{
				Range:   loc.Range,
				NewText: newName,
			})
		}
		return edit, nil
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
	vendorPaths, err := s.vendorImportPaths(ctx, id)
	if err != nil {
		return nil, err
	}
	dependencyPaths, err := s.dependencyImportPaths(ctx, id)
	if err != nil {
		return nil, err
	}
	items := make([]completionItem, 0, len(paths)+len(localPaths)+len(vendorPaths)+len(dependencyPaths))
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
	for _, path := range vendorPaths {
		if seen[path] || (prefix != "" && !strings.HasPrefix(path, prefix)) {
			continue
		}
		seen[path] = true
		items = append(items, completionItem{
			Label:    path,
			Kind:     completionItemKindModule,
			Detail:   "vendor package",
			SortText: completionSortText(completionItemKindModule, path),
		})
	}
	for _, path := range dependencyPaths {
		if seen[path] || (prefix != "" && !strings.HasPrefix(path, prefix)) {
			continue
		}
		seen[path] = true
		items = append(items, completionItem{
			Label:    path,
			Kind:     completionItemKindModule,
			Detail:   "dependency module",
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
		paths, err := workspace.ModuleImportPaths(root)
		if err != nil {
			return nil, err
		}
		workspacePaths, err := workspace.WorkspaceModuleImportPaths(root)
		if err != nil {
			return nil, err
		}
		return mergeImportPaths(paths, workspacePaths), nil
	})
}

func (s *Server) vendorImportPaths(ctx context.Context, id golemfile.ID) ([]string, error) {
	root, ok := workspace.NearestModuleRoot(id)
	if !ok {
		return nil, nil
	}
	key := db.QueryKey{Kind: "workspace.vendorImportPaths", Key: root}
	return db.Get(ctx, s.db, key, func(ctx context.Context) ([]string, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return workspace.VendorImportPaths(root)
	})
}

func (s *Server) dependencyImportPaths(ctx context.Context, id golemfile.ID) ([]string, error) {
	root, ok := workspace.NearestModuleRoot(id)
	if !ok {
		return nil, nil
	}
	key := db.QueryKey{Kind: "workspace.dependencyImportPaths", Key: root + "|" + workspace.DefaultModuleCache()}
	return db.Get(ctx, s.db, key, func(ctx context.Context) ([]string, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return workspace.DependencyImportPaths(root, workspace.DefaultModuleCache())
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
		if importPath, err := s.localDirectImportPath(ctx, id, qualifier, content); err != nil || importPath != "" {
			return importPath, err
		}
		return semantic.DirectImportPath(ctx, semantic.File{
			URI:     string(id),
			Content: content,
		}, qualifier)
	})
}

func (s *Server) localDirectImportPath(ctx context.Context, id golemfile.ID, qualifier string, content []byte) (string, error) {
	aliases, unaliased, err := semantic.DirectImportSpecs(ctx, semantic.File{
		URI:     string(id),
		Content: content,
	})
	if err != nil {
		return "", err
	}
	if importPath := aliases[qualifier]; importPath != "" {
		return importPath, nil
	}
	for _, importPath := range unaliased {
		dirURI, ok, err := s.localImportPathDir(id, importPath)
		if err != nil {
			return "", err
		}
		if !ok {
			continue
		}
		name, err := s.packageDirName(ctx, dirURI)
		if err != nil {
			return "", err
		}
		if name == qualifier {
			return importPath, nil
		}
	}
	for _, importPath := range unaliased {
		if importPathBase(importPath) == qualifier {
			return importPath, nil
		}
	}
	return "", nil
}

func (s *Server) localImportPathDir(id golemfile.ID, importPath string) (string, bool, error) {
	root, ok := workspace.NearestModuleRoot(id)
	if !ok {
		return "", false, nil
	}
	dirURI, ok, err := workspace.ImportPathDir(root, importPath)
	if err != nil || ok {
		return dirURI, ok, err
	}
	return workspace.WorkspaceImportPathDir(root, importPath)
}

func (s *Server) vendorImportPathDir(id golemfile.ID, importPath string) (string, bool) {
	root, ok := workspace.NearestModuleRoot(id)
	if !ok {
		return "", false
	}
	return workspace.VendorImportPathDir(root, importPath)
}

func (s *Server) dependencyImportPathDir(id golemfile.ID, importPath string) (string, bool, error) {
	root, ok := workspace.NearestModuleRoot(id)
	if !ok {
		return "", false, nil
	}
	return workspace.DependencyImportPathDir(root, importPath, workspace.DefaultModuleCache())
}

func (s *Server) newSourceImporter(ctx context.Context, from golemfile.ID) types.Importer {
	return &sourceImporter{
		server:   s,
		ctx:      ctx,
		from:     from,
		fallback: importer.Default(),
		seen:     make(map[string]*types.Package),
		loading:  make(map[string]bool),
	}
}

type sourceImporter struct {
	server   *Server
	ctx      context.Context
	from     golemfile.ID
	fallback types.Importer
	seen     map[string]*types.Package
	loading  map[string]bool
}

func (i *sourceImporter) Import(path string) (*types.Package, error) {
	return i.ImportFrom(path, "", 0)
}

func (i *sourceImporter) ImportFrom(path, srcDir string, mode types.ImportMode) (*types.Package, error) {
	if pkg := i.seen[path]; pkg != nil {
		return pkg, nil
	}
	if i.loading[path] {
		return types.NewPackage(path, importPathBase(path)), nil
	}
	if err := i.ctx.Err(); err != nil {
		return nil, err
	}

	dirURI, ok, err := i.server.sourceImportPathDir(i.from, path)
	if err != nil {
		return nil, err
	}
	if !ok {
		if importerFrom, ok := i.fallback.(types.ImporterFrom); ok {
			return importerFrom.ImportFrom(path, srcDir, mode)
		}
		return i.fallback.Import(path)
	}

	i.loading[path] = true
	defer delete(i.loading, path)

	files, err := i.server.semanticPackageDirFiles(i.ctx, dirURI)
	if err != nil {
		return nil, err
	}
	pkg, err := semantic.TypeCheckPackage(i.ctx, files, path, i)
	if err != nil {
		return nil, err
	}
	i.seen[path] = pkg
	return pkg, nil
}

func (s *Server) sourceImportPathDir(id golemfile.ID, importPath string) (string, bool, error) {
	dirURI, ok, err := s.localImportPathDir(id, importPath)
	if err != nil || ok {
		return dirURI, ok, err
	}
	if dirURI, ok := s.vendorImportPathDir(id, importPath); ok {
		return dirURI, true, nil
	}
	return s.dependencyImportPathDir(id, importPath)
}

func (s *Server) semanticPackageDirFiles(ctx context.Context, dirURI string) ([]semantic.File, error) {
	if err := s.scanPackageDir(dirURI); err != nil {
		return nil, err
	}
	var files []semantic.File
	for _, fileID := range s.db.FileIDs(ctx) {
		if workspace.FileDir(fileID) != dirURI {
			continue
		}
		include, err := s.fileIncluded(ctx, fileID)
		if err != nil {
			return nil, err
		}
		if !include {
			continue
		}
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

func (s *Server) packageDirName(ctx context.Context, dirURI string) (string, error) {
	key := db.QueryKey{Kind: "package.dirName", Key: dirURI + "|" + s.currentBuildConfig().String()}
	return db.Get(ctx, s.db, key, func(ctx context.Context) (string, error) {
		if err := s.scanPackageDir(dirURI); err != nil {
			return "", err
		}
		for _, fileID := range s.db.FileIDs(ctx) {
			if workspace.FileDir(fileID) != dirURI {
				continue
			}
			include, err := s.fileIncluded(ctx, fileID)
			if err != nil {
				return "", err
			}
			if !include {
				continue
			}
			name, err := s.packageName(ctx, fileID)
			if err != nil {
				return "", err
			}
			if name != "" {
				return name, nil
			}
		}
		return "", nil
	})
}

func (s *Server) packageDirDeclarations(ctx context.Context, dirURI string) ([]parse.Decl, error) {
	if err := s.scanPackageDir(dirURI); err != nil {
		return nil, err
	}
	key := db.QueryKey{Kind: "package.dirDecls", Key: dirURI + "|" + s.currentBuildConfig().String()}
	return db.Get(ctx, s.db, key, func(ctx context.Context) ([]parse.Decl, error) {
		var decls []parse.Decl
		for _, fileID := range s.db.FileIDs(ctx) {
			if workspace.FileDir(fileID) != dirURI {
				continue
			}
			include, err := s.fileIncluded(ctx, fileID)
			if err != nil {
				return nil, err
			}
			if !include {
				continue
			}
			fileDecls, err := s.declarations(ctx, fileID)
			if err != nil {
				return nil, err
			}
			decls = append(decls, fileDecls...)
		}
		return decls, nil
	})
}

func (s *Server) exportSurfaceForImportPath(ctx context.Context, importPath string) (semantic.ExportSurface, error) {
	key := db.QueryKey{Kind: "semantic.exportSurfaceForImportPath", Key: importPath}
	return db.Get(ctx, s.db, key, func(ctx context.Context) (semantic.ExportSurface, error) {
		if surface, ok, err := s.exportSurfaceCache.Load(ctx, importPath); err == nil && ok {
			return surface, nil
		}
		surface, err := semantic.ExportSurfaceForImportPath(ctx, importPath)
		if err != nil {
			return semantic.ExportSurface{}, err
		}
		_ = s.exportSurfaceCache.Store(ctx, surface)
		return surface, nil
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
		seen := make(map[golemfile.ID]bool, len(files))
		for _, file := range files {
			seen[file.ID] = true
			if s.isOpen(file.ID) {
				continue
			}
			s.db.SetFile(file.ID, 0, file.Content)
		}
		for _, id := range s.db.FileIDs(context.Background()) {
			if s.isOpen(id) || seen[id] || !workspace.FileInRoot(root, id) {
				continue
			}
			if snapshot, ok := s.db.File(id); ok && snapshot.Version != 0 {
				continue
			}
			s.db.DeleteFile(id)
		}
	}
	return nil
}

func (s *Server) applyWatchedFileChanges(ctx context.Context, changes []fileEvent) error {
	if len(changes) == 0 {
		return nil
	}
	s.db.ClearMemo()
	for _, change := range changes {
		id := golemfile.ID(change.URI)
		switch change.Type {
		case fileChangeTypeCreated, fileChangeTypeChanged:
			if s.isOpen(id) {
				continue
			}
			content, ok, err := readDiskFile(id)
			if err != nil {
				return err
			}
			if ok {
				s.db.SetFile(id, 0, content)
				if strings.HasSuffix(change.URI, ".go") {
					if err := s.publishDiagnostics(ctx, id); err != nil {
						return err
					}
				}
			} else {
				s.db.DeleteFile(id)
			}
		case fileChangeTypeDeleted:
			if s.isOpen(id) {
				continue
			}
			s.db.DeleteFile(id)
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

func (s *Server) setExportSurfaceCache(cache cache.ExportSurfaceCache) {
	s.configMu.Lock()
	defer s.configMu.Unlock()
	s.exportSurfaceCache = cache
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

func (s *Server) selectorQualifierAt(ctx context.Context, id golemfile.ID, pos position) (string, bool, error) {
	key := db.QueryKey{Kind: "parse.selectorQualifierAt", Key: positionKey(id, pos)}
	result, err := db.Get(ctx, s.db, key, func(ctx context.Context) (selectorQualifierResult, error) {
		content, ok := s.db.FileContent(ctx, id)
		if !ok {
			return selectorQualifierResult{}, nil
		}
		qualifier, ok := selectorQualifierAt(content, pos)
		return selectorQualifierResult{Qualifier: qualifier, OK: ok}, nil
	})
	return result.Qualifier, result.OK, err
}

func (s *Server) selectorChainAt(ctx context.Context, id golemfile.ID, pos position) ([]string, bool, error) {
	key := db.QueryKey{Kind: "parse.selectorChainAt", Key: positionKey(id, pos)}
	result, err := db.Get(ctx, s.db, key, func(ctx context.Context) (selectorChainResult, error) {
		content, ok := s.db.FileContent(ctx, id)
		if !ok {
			return selectorChainResult{}, nil
		}
		chain, ok := selectorChainAt(content, pos)
		return selectorChainResult{Chain: chain, OK: ok}, nil
	})
	return result.Chain, result.OK, err
}

type selectorQualifierResult struct {
	Qualifier string
	OK        bool
}

type selectorChainResult struct {
	Chain []string
	OK    bool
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

func validRenameIdentifier(name string) bool {
	if name == "_" {
		return false
	}
	expr, err := parser.ParseExpr(name)
	if err != nil {
		return false
	}
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Name == name
}

func importPathBase(importPath string) string {
	index := strings.LastIndex(importPath, "/")
	if index < 0 {
		return importPath
	}
	return importPath[index+1:]
}

func mergeImportPaths(groups ...[]string) []string {
	seen := make(map[string]bool)
	var merged []string
	for _, group := range groups {
		for _, importPath := range group {
			if seen[importPath] {
				continue
			}
			seen[importPath] = true
			merged = append(merged, importPath)
		}
	}
	return merged
}

func selectorQualifierAt(content []byte, pos position) (string, bool) {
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
		return "", false
	}

	lineEnd := len(content)
	if next := bytes.IndexByte(content[lineStart:], '\n'); next >= 0 {
		lineEnd = lineStart + next
	}
	cursor := min(lineStart+pos.Character, lineEnd)
	selectorStart := cursor
	for selectorStart > lineStart && isIdentifierByte(content[selectorStart-1]) {
		selectorStart--
	}
	selectorEnd := cursor
	for selectorEnd < lineEnd && isIdentifierByte(content[selectorEnd]) {
		selectorEnd++
	}
	if selectorStart == selectorEnd || selectorStart <= lineStart || content[selectorStart-1] != '.' {
		return "", false
	}
	qualifierEnd := selectorStart - 1
	qualifierStart := qualifierEnd
	for qualifierStart > lineStart && isIdentifierByte(content[qualifierStart-1]) {
		qualifierStart--
	}
	if qualifierStart == qualifierEnd {
		return "", false
	}
	return string(content[qualifierStart:qualifierEnd]), true
}

func selectorChainAt(content []byte, pos position) ([]string, bool) {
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
		return nil, false
	}

	lineEnd := len(content)
	if next := bytes.IndexByte(content[lineStart:], '\n'); next >= 0 {
		lineEnd = lineStart + next
	}
	cursor := min(lineStart+pos.Character, lineEnd)
	identStart := cursor
	for identStart > lineStart && isIdentifierByte(content[identStart-1]) {
		identStart--
	}
	identEnd := cursor
	for identEnd < lineEnd && isIdentifierByte(content[identEnd]) {
		identEnd++
	}
	if identStart == identEnd {
		return nil, false
	}

	start := identStart
	for start > lineStart {
		if content[start-1] != '.' {
			break
		}
		prevEnd := start - 1
		prevStart := prevEnd
		for prevStart > lineStart && isIdentifierByte(content[prevStart-1]) {
			prevStart--
		}
		if prevStart == prevEnd {
			break
		}
		start = prevStart
	}
	end := identEnd
	for end < lineEnd {
		if content[end] != '.' {
			break
		}
		nextStart := end + 1
		nextEnd := nextStart
		for nextEnd < lineEnd && isIdentifierByte(content[nextEnd]) {
			nextEnd++
		}
		if nextStart == nextEnd {
			break
		}
		end = nextEnd
	}

	raw := strings.Split(string(content[start:end]), ".")
	chain := raw[:0]
	for _, item := range raw {
		if item != "" {
			chain = append(chain, item)
		}
	}
	if len(chain) < 2 {
		return nil, false
	}
	return chain, true
}

func importedReceiverTypeInFile(content []byte, name string) (string, string, bool) {
	file, err := parser.ParseFile(token.NewFileSet(), "", content, parser.SkipObjectResolution)
	if err != nil && file == nil {
		return "", "", false
	}
	var qualifier, receiver string
	found := false
	ast.Inspect(file, func(node ast.Node) bool {
		if found {
			return false
		}
		gen, ok := node.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			return true
		}
		qualifier, receiver, found = importedReceiverTypeInGenDecl(gen, name)
		return !found
	})
	return qualifier, receiver, found
}

func importedReceiverTypeInGenDecl(gen *ast.GenDecl, name string) (string, string, bool) {
	for _, spec := range gen.Specs {
		value, ok := spec.(*ast.ValueSpec)
		if !ok || value.Type == nil {
			continue
		}
		qualifier, receiver, ok := importedReceiverTypeExpr(value.Type)
		if !ok {
			continue
		}
		for _, candidate := range value.Names {
			if candidate.Name == name {
				return qualifier, receiver, true
			}
		}
	}
	return "", "", false
}

func importedReceiverTypeExpr(expr ast.Expr) (string, string, bool) {
	switch expr := expr.(type) {
	case *ast.SelectorExpr:
		qualifier, ok := expr.X.(*ast.Ident)
		if !ok {
			return "", "", false
		}
		return qualifier.Name, expr.Sel.Name, true
	case *ast.StarExpr:
		return importedReceiverTypeExpr(expr.X)
	default:
		return "", "", false
	}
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
