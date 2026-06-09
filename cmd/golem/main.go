package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/bbw9n/golem/internal/db"
	golemfile "github.com/bbw9n/golem/internal/file"
	"github.com/bbw9n/golem/internal/lsp"
	"github.com/bbw9n/golem/internal/workspace"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stderr)
		return errors.New("missing command")
	}

	switch args[0] {
	case "serve", "lsp":
		logger := log.New(stderr, "golem-ls: ", log.LstdFlags|log.Lmicroseconds)
		server := lsp.NewServer(os.Stdin, os.Stdout, logger)
		return server.Run()
	case "definition", "def":
		return runPositionQuery(args[1:], stdout, stderr, "definition", func(ctx context.Context, server *lsp.Server, file string, pos lsp.Position) (any, error) {
			return server.QueryDefinition(ctx, file, pos)
		})
	case "references", "refs":
		return runReferences(args[1:], stdout, stderr)
	case "rename":
		return runRename(args[1:], stdout, stderr)
	case "hover":
		return runPositionQuery(args[1:], stdout, stderr, "hover", func(ctx context.Context, server *lsp.Server, file string, pos lsp.Position) (any, error) {
			return server.QueryHover(ctx, file, pos)
		})
	case "completion", "complete":
		return runPositionQuery(args[1:], stdout, stderr, "completion", func(ctx context.Context, server *lsp.Server, file string, pos lsp.Position) (any, error) {
			return server.QueryCompletion(ctx, file, pos)
		})
	case "document-symbols", "symbols":
		return runDocumentSymbols(args[1:], stdout, stderr)
	case "diagnostics", "diag":
		return runDiagnostics(args[1:], stdout, stderr)
	case "workspace-symbols", "ws-symbols":
		return runWorkspaceSymbols(args[1:], stdout, stderr)
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

type commonFlags struct {
	file      string
	root      string
	line      int
	column    int
	character int
	zeroBased bool
	stats     bool
}

func runPositionQuery(args []string, stdout, stderr io.Writer, name string, query func(context.Context, *lsp.Server, string, lsp.Position) (any, error)) error {
	fs, common := newPositionFlagSet(name, stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	pos, err := common.position()
	if err != nil {
		return err
	}
	server, err := newQueryServer(*common, stderr)
	if err != nil {
		return err
	}
	result, err := query(context.Background(), server, common.file, pos)
	if err != nil {
		return err
	}
	return writeJSON(stdout, queryOutput{Result: result, Stats: optionalStats(common.stats, server)})
}

func runReferences(args []string, stdout, stderr io.Writer) error {
	fs, common := newPositionFlagSet("references", stderr)
	includeDeclaration := fs.Bool("include-declaration", false, "include declaration location")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pos, err := common.position()
	if err != nil {
		return err
	}
	server, err := newQueryServer(*common, stderr)
	if err != nil {
		return err
	}
	result, err := server.QueryReferences(context.Background(), common.file, pos, *includeDeclaration)
	if err != nil {
		return err
	}
	return writeJSON(stdout, queryOutput{Result: result, Stats: optionalStats(common.stats, server)})
}

func runRename(args []string, stdout, stderr io.Writer) error {
	fs, common := newPositionFlagSet("rename", stderr)
	newName := fs.String("new-name", "", "new identifier name")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *newName == "" {
		return errors.New("missing --new-name")
	}
	pos, err := common.position()
	if err != nil {
		return err
	}
	server, err := newQueryServer(*common, stderr)
	if err != nil {
		return err
	}
	result, err := server.QueryRename(context.Background(), common.file, pos, *newName)
	if err != nil {
		return err
	}
	return writeJSON(stdout, queryOutput{Result: result, Stats: optionalStats(common.stats, server)})
}

func runDocumentSymbols(args []string, stdout, stderr io.Writer) error {
	fs, common := newFileFlagSet("document-symbols", stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if common.file == "" {
		return errors.New("missing --file")
	}
	server, err := newQueryServer(*common, stderr)
	if err != nil {
		return err
	}
	result, err := server.QueryDocumentSymbols(context.Background(), common.file)
	if err != nil {
		return err
	}
	return writeJSON(stdout, queryOutput{Result: result, Stats: optionalStats(common.stats, server)})
}

func runDiagnostics(args []string, stdout, stderr io.Writer) error {
	fs, common := newFileFlagSet("diagnostics", stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if common.file == "" {
		return errors.New("missing --file")
	}
	server, err := newQueryServer(*common, stderr)
	if err != nil {
		return err
	}
	result, err := server.QueryDiagnostics(context.Background(), common.file)
	if err != nil {
		return err
	}
	return writeJSON(stdout, queryOutput{Result: result, Stats: optionalStats(common.stats, server)})
}

func runWorkspaceSymbols(args []string, stdout, stderr io.Writer) error {
	common := commonFlags{}
	fs := flag.NewFlagSet("workspace-symbols", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&common.root, "root", ".", "workspace root path")
	fs.BoolVar(&common.stats, "stats", false, "include query stats")
	query := fs.String("query", "", "symbol query")
	if err := fs.Parse(args); err != nil {
		return err
	}
	server, err := newQueryServer(common, stderr)
	if err != nil {
		return err
	}
	result, err := server.QueryWorkspaceSymbols(context.Background(), *query)
	if err != nil {
		return err
	}
	return writeJSON(stdout, queryOutput{Result: result, Stats: optionalStats(common.stats, server)})
}

func newPositionFlagSet(name string, stderr io.Writer) (*flag.FlagSet, *commonFlags) {
	fs, common := newFileFlagSet(name, stderr)
	fs.IntVar(&common.line, "line", 0, "line number, 1-based by default")
	fs.IntVar(&common.column, "column", 0, "column number, 1-based by default")
	fs.IntVar(&common.character, "character", 0, "character number, 1-based by default")
	fs.BoolVar(&common.zeroBased, "zero-based", false, "treat line and column/character as zero-based")
	return fs, common
}

func newFileFlagSet(name string, stderr io.Writer) (*flag.FlagSet, *commonFlags) {
	common := commonFlags{line: -1, column: -1, character: -1}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&common.file, "file", "", "Go source file path")
	fs.StringVar(&common.root, "root", "", "workspace root path")
	fs.BoolVar(&common.stats, "stats", false, "include query stats")
	return fs, &common
}

func (f commonFlags) position() (lsp.Position, error) {
	if f.file == "" {
		return lsp.Position{}, errors.New("missing --file")
	}
	if f.line < 0 {
		return lsp.Position{}, errors.New("missing --line")
	}
	column := f.column
	if column < 0 {
		column = f.character
	}
	if column < 0 {
		return lsp.Position{}, errors.New("missing --column")
	}
	if f.zeroBased {
		return lsp.Position{Line: f.line, Character: column}, nil
	}
	if f.line == 0 || column == 0 {
		return lsp.Position{}, errors.New("--line and --column must be positive unless --zero-based is set")
	}
	return lsp.Position{Line: f.line - 1, Character: column - 1}, nil
}

func newQueryServer(common commonFlags, stderr io.Writer) (*lsp.Server, error) {
	server := lsp.NewQueryServer(log.New(stderr, "golem: ", log.LstdFlags|log.Lmicroseconds))
	roots, err := workspaceRoots(common)
	if err != nil {
		return nil, err
	}
	if err := server.SetWorkspaceRootPaths(roots); err != nil {
		return nil, err
	}
	return server, nil
}

func workspaceRoots(common commonFlags) ([]string, error) {
	if common.root != "" {
		return splitList(common.root), nil
	}
	if common.file != "" {
		abs, err := filepath.Abs(common.file)
		if err != nil {
			return nil, err
		}
		id := workspace.FileURI(abs)
		if root, ok := workspace.NearestModuleRoot(golemfile.ID(id)); ok {
			return []string{root}, nil
		}
		return []string{filepath.Dir(abs)}, nil
	}
	return []string{"."}, nil
}

func splitList(value string) []string {
	parts := strings.Split(value, string(os.PathListSeparator))
	roots := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			roots = append(roots, part)
		}
	}
	return roots
}

type queryOutput struct {
	Result any                      `json:"result"`
	Stats  map[string]db.QueryStats `json:"stats,omitempty"`
}

func optionalStats(enabled bool, server *lsp.Server) map[string]db.QueryStats {
	if !enabled {
		return nil
	}
	stats := server.QueryStats()
	out := make(map[string]db.QueryStats, len(stats))
	for key, value := range stats {
		out[key.String()] = value
	}
	return out
}

func writeJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func printUsage(out io.Writer) {
	fmt.Fprintln(out, `usage: golem <command> [flags]

Commands:
  serve                         run the LSP server over stdio
  definition|def                go to definition
  references|refs               find package-local references
  rename                        compute package-local rename edits
  hover                         show hover text
  completion|complete           show completion items
  document-symbols|symbols      list symbols in one file
  diagnostics|diag              show parse and package-local type diagnostics
  workspace-symbols|ws-symbols  search symbols under workspace roots

Position flags are 1-based by default:
  --file path --line N --column N

Common flags:
  --root path                   workspace root; path-list separators are allowed
  --stats                       include per-query timing/counter stats
  --zero-based                  use LSP-style zero-based positions`)
}
