package semantic

import (
	"context"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"

	"github.com/bbw9n/golem/internal/parse"
)

type File struct {
	URI     string
	Content []byte
}

type Hover struct {
	Range parse.Range
	Text  string
}

type checkResult struct {
	fset        *token.FileSet
	files       []*ast.File
	target      *ast.File
	pkg         *types.Package
	info        *types.Info
	diagnostics []parse.Diagnostic
}

// HoverAt type-checks a single package and returns type information for the
// identifier at pos. Positions are 1-based.
func HoverAt(ctx context.Context, files []File, targetURI string, pos parse.Position) (*Hover, error) {
	checked, err := checkPackage(ctx, files, targetURI)
	if err != nil || checked.target == nil {
		return nil, err
	}

	ident := identAt(checked.fset, checked.target, pos)
	if ident == nil {
		return nil, nil
	}

	obj := checked.info.Uses[ident]
	if obj == nil {
		obj = checked.info.Defs[ident]
	}
	if obj == nil {
		return nil, nil
	}
	return &Hover{
		Range: identRange(checked.fset, ident),
		Text:  types.ObjectString(obj, qualifier),
	}, nil
}

// TypeDiagnostics returns package-local type errors. It intentionally does not
// run analyzers or whole-workspace diagnostics.
func TypeDiagnostics(ctx context.Context, files []File, targetURI string) ([]parse.Diagnostic, error) {
	checked, err := checkPackage(ctx, files, targetURI)
	if err != nil {
		return nil, err
	}

	if targetURI == "" {
		return checked.diagnostics, nil
	}
	diagnostics := make([]parse.Diagnostic, 0, len(checked.diagnostics))
	for _, diagnostic := range checked.diagnostics {
		if diagnostic.URI == targetURI {
			diagnostics = append(diagnostics, diagnostic)
		}
	}
	return diagnostics, nil
}

// PackageSymbols returns package-scope objects for lightweight completion
// details. It includes unexported names because callers are in the same package.
func PackageSymbols(ctx context.Context, files []File, targetURI string) ([]ImportedSymbol, error) {
	checked, err := checkPackage(ctx, files, targetURI)
	if err != nil || checked.pkg == nil {
		return nil, err
	}

	scope := checked.pkg.Scope()
	names := scope.Names()
	symbols := make([]ImportedSymbol, 0, len(names))
	for _, name := range names {
		obj := scope.Lookup(name)
		if obj == nil {
			continue
		}
		symbols = append(symbols, ImportedSymbol{
			Name:   name,
			Kind:   objectKind(obj),
			Detail: types.ObjectString(obj, qualifier),
		})
	}
	return symbols, nil
}

func checkPackage(ctx context.Context, files []File, targetURI string) (checkResult, error) {
	if err := ctx.Err(); err != nil {
		return checkResult{}, err
	}

	fset := token.NewFileSet()
	parsed := make([]*ast.File, 0, len(files))
	var target *ast.File
	for _, file := range files {
		parsedFile, err := parser.ParseFile(fset, file.URI, file.Content, parser.AllErrors|parser.SkipObjectResolution)
		if err != nil && parsedFile == nil {
			continue
		}
		parsed = append(parsed, parsedFile)
		if file.URI == targetURI {
			target = parsedFile
		}
	}

	info := &types.Info{
		Defs:  make(map[*ast.Ident]types.Object),
		Uses:  make(map[*ast.Ident]types.Object),
		Types: make(map[ast.Expr]types.TypeAndValue),
	}
	var diagnostics []parse.Diagnostic
	config := types.Config{
		Importer: importer.Default(),
		Error: func(err error) {
			if diagnostic, ok := diagnosticFromTypeError(fset, err); ok {
				diagnostics = append(diagnostics, diagnostic)
			}
		},
	}
	packageName := "main"
	if target != nil && target.Name != nil && target.Name.Name != "" {
		packageName = target.Name.Name
	} else if len(parsed) > 0 && parsed[0].Name != nil && parsed[0].Name.Name != "" {
		packageName = parsed[0].Name.Name
	}
	if packageName == "" {
		packageName = "main"
	}
	var pkg *types.Package
	if len(parsed) > 0 {
		checkedPkg, err := config.Check(packageName, fset, parsed, info)
		pkg = checkedPkg
		// go/types may report package errors while still filling Info maps.
		_ = err
	}
	return checkResult{
		fset:        fset,
		files:       parsed,
		target:      target,
		pkg:         pkg,
		info:        info,
		diagnostics: diagnostics,
	}, nil
}

func diagnosticFromTypeError(fset *token.FileSet, err error) (parse.Diagnostic, bool) {
	typeErr, ok := err.(types.Error)
	if !ok {
		return parse.Diagnostic{}, false
	}
	pos := fset.Position(typeErr.Pos)
	if pos.Filename == "" {
		return parse.Diagnostic{}, false
	}
	if pos.Line <= 0 {
		pos.Line = 1
	}
	if pos.Column <= 0 {
		pos.Column = 1
	}
	return parse.Diagnostic{
		URI:     pos.Filename,
		Message: typeErr.Msg,
		Range: parse.Range{
			Start: parse.Position{Line: pos.Line, Column: pos.Column},
			End:   parse.Position{Line: pos.Line, Column: pos.Column + 1},
		},
	}, true
}

func identAt(fset *token.FileSet, file *ast.File, pos parse.Position) *ast.Ident {
	var found *ast.Ident
	ast.Inspect(file, func(node ast.Node) bool {
		if found != nil {
			return false
		}
		ident, ok := node.(*ast.Ident)
		if !ok || ident.Name == "_" {
			return true
		}
		if containsPosition(fset, ident, pos) {
			found = ident
			return false
		}
		return true
	})
	return found
}

func containsPosition(fset *token.FileSet, node ast.Node, pos parse.Position) bool {
	start := toPosition(fset.Position(node.Pos()))
	end := toPosition(fset.Position(node.End()))
	if beforePosition(pos, start) {
		return false
	}
	return beforePosition(pos, end)
}

func beforePosition(a, b parse.Position) bool {
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	return a.Column < b.Column
}

func identRange(fset *token.FileSet, ident *ast.Ident) parse.Range {
	return parse.Range{
		Start: toPosition(fset.Position(ident.Pos())),
		End:   toPosition(fset.Position(ident.End())),
	}
}

func toPosition(pos token.Position) parse.Position {
	return parse.Position{
		Line:   pos.Line,
		Column: pos.Column,
	}
}

func qualifier(pkg *types.Package) string {
	if pkg == nil {
		return ""
	}
	return pkg.Name()
}
