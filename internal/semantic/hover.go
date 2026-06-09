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

type Definition struct {
	URI   string
	Range parse.Range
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

// DefinitionAt type-checks a package and returns the definition location for
// the identifier at pos. If importer is nil, the default export-data importer is
// used.
func DefinitionAt(ctx context.Context, files []File, targetURI string, pos parse.Position, importer types.Importer) (*Definition, error) {
	checked, err := checkPackageWithImporter(ctx, files, targetURI, importer)
	if err != nil || checked.target == nil {
		return nil, err
	}

	if selector := selectorAt(checked.fset, checked.target, pos); selector != nil {
		if selection := checked.info.Selections[selector]; selection != nil {
			return definitionForObject(checked.fset, selection.Obj()), nil
		}
		if obj := checked.info.Uses[selector.Sel]; obj != nil {
			return definitionForObject(checked.fset, obj), nil
		}
	}

	ident := identAt(checked.fset, checked.target, pos)
	if ident == nil {
		return nil, nil
	}
	obj := objectForDefinition(checked, ident)
	if obj == nil {
		return nil, nil
	}
	return definitionForObject(checked.fset, obj), nil
}

func SelectorDefinition(ctx context.Context, files []File, targetURI string, line int, selectorName string, importer types.Importer) (*Definition, error) {
	checked, err := checkPackageWithImporter(ctx, files, targetURI, importer)
	if err != nil || checked.target == nil || selectorName == "" {
		return nil, err
	}
	for selector, selection := range checked.info.Selections {
		if selector.Sel == nil || selector.Sel.Name != selectorName || selection == nil {
			continue
		}
		if checked.fset.Position(selector.Sel.Pos()).Line == line {
			return definitionForObject(checked.fset, selection.Obj()), nil
		}
	}
	return nil, nil
}

func definitionForObject(fset *token.FileSet, obj types.Object) *Definition {
	if obj == nil {
		return nil
	}
	objPos := fset.Position(obj.Pos())
	if objPos.Filename == "" || objPos.Line <= 0 || objPos.Column <= 0 {
		return nil
	}
	return &Definition{
		URI: objPos.Filename,
		Range: parse.Range{
			Start: parse.Position{Line: objPos.Line, Column: objPos.Column},
			End:   parse.Position{Line: objPos.Line, Column: objPos.Column + len(obj.Name())},
		},
	}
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
	return checkPackageWithImporter(ctx, files, targetURI, importer.Default())
}

func TypeCheckPackage(ctx context.Context, files []File, importPath string, importer types.Importer) (*types.Package, error) {
	checked, err := checkPackageWithPath(ctx, files, "", importPath, importer)
	if err != nil {
		return nil, err
	}
	if checked.pkg != nil {
		return checked.pkg, nil
	}
	return types.NewPackage(importPath, packageNameFromFiles(checked.files)), nil
}

func checkPackageWithImporter(ctx context.Context, files []File, targetURI string, importer types.Importer) (checkResult, error) {
	return checkPackageWithPath(ctx, files, targetURI, "", importer)
}

func checkPackageWithPath(ctx context.Context, files []File, targetURI, packagePath string, importer types.Importer) (checkResult, error) {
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
		Defs:       make(map[*ast.Ident]types.Object),
		Uses:       make(map[*ast.Ident]types.Object),
		Types:      make(map[ast.Expr]types.TypeAndValue),
		Selections: make(map[*ast.SelectorExpr]*types.Selection),
	}
	var diagnostics []parse.Diagnostic
	if importer == nil {
		importer = importerDefault()
	}
	config := types.Config{
		Importer: importer,
		Error: func(err error) {
			if diagnostic, ok := diagnosticFromTypeError(fset, err); ok {
				diagnostics = append(diagnostics, diagnostic)
			}
		},
	}
	packageName := packageNameFromTarget(target, parsed)
	var pkg *types.Package
	if len(parsed) > 0 {
		checkPath := packageName
		if packagePath != "" {
			checkPath = packagePath
		}
		checkedPkg, err := config.Check(checkPath, fset, parsed, info)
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

func importerDefault() types.Importer {
	return importer.Default()
}

func packageNameFromTarget(target *ast.File, files []*ast.File) string {
	if target != nil && target.Name != nil && target.Name.Name != "" {
		return target.Name.Name
	}
	return packageNameFromFiles(files)
}

func packageNameFromFiles(files []*ast.File) string {
	if len(files) > 0 && files[0].Name != nil && files[0].Name.Name != "" {
		return files[0].Name.Name
	}
	return "main"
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
		ident, ok := node.(*ast.Ident)
		if !ok || ident.Name == "_" {
			return true
		}
		if containsPosition(fset, ident, pos) {
			found = ident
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

func objectForDefinition(checked checkResult, ident *ast.Ident) types.Object {
	if obj := checked.info.Defs[ident]; obj != nil {
		return obj
	}
	if obj := checked.info.Uses[ident]; obj != nil {
		return obj
	}
	for selector, selection := range checked.info.Selections {
		if selector.Sel == ident && selection != nil {
			return selection.Obj()
		}
	}
	return nil
}

func selectorAt(fset *token.FileSet, file *ast.File, pos parse.Position) *ast.SelectorExpr {
	var found *ast.SelectorExpr
	ast.Inspect(file, func(node ast.Node) bool {
		if found != nil {
			return false
		}
		selector, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if containsPosition(fset, selector.Sel, pos) {
			found = selector
			return false
		}
		return true
	})
	return found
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
