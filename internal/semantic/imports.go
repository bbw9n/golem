package semantic

import (
	"context"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"strconv"
)

type ImportedSymbol struct {
	Name   string
	Kind   string
	Detail string
}

type ExportSurface struct {
	ImportPath string
	Package    string
	Symbols    []ImportedSymbol
}

// DirectImportPath resolves a file-local import qualifier to an import path.
func DirectImportPath(ctx context.Context, file File, qualifier string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file.URI, file.Content, parser.ImportsOnly|parser.SkipObjectResolution)
	if err != nil && parsed == nil {
		return "", err
	}

	imp := importer.Default()
	for _, spec := range parsed.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		pkg, err := imp.Import(path)
		if err != nil {
			continue
		}
		if importQualifier(spec, pkg) != qualifier {
			continue
		}
		return path, nil
	}
	return "", nil
}

func DirectImportSpecs(ctx context.Context, file File) (map[string]string, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file.URI, file.Content, parser.ImportsOnly|parser.SkipObjectResolution)
	if err != nil && parsed == nil {
		return nil, nil, err
	}

	aliases := make(map[string]string)
	var unaliased []string
	for _, spec := range parsed.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if spec.Name == nil {
			unaliased = append(unaliased, path)
			continue
		}
		if spec.Name.Name == "." || spec.Name.Name == "_" {
			continue
		}
		aliases[spec.Name.Name] = path
	}
	return aliases, unaliased, nil
}

// ExportSurfaceForImportPath returns a compact exported symbol surface for an
// import path. Callers can cache this independently from file-local aliases.
func ExportSurfaceForImportPath(ctx context.Context, importPath string) (ExportSurface, error) {
	if err := ctx.Err(); err != nil {
		return ExportSurface{}, err
	}
	if importPath == "" {
		return ExportSurface{}, nil
	}

	pkg, err := importer.Default().Import(importPath)
	if err != nil {
		return ExportSurface{}, err
	}
	return ExportSurface{
		ImportPath: importPath,
		Package:    pkg.Name(),
		Symbols:    exportedSymbols(pkg),
	}, nil
}

func importQualifier(spec *ast.ImportSpec, pkg *types.Package) string {
	if spec.Name != nil {
		if spec.Name.Name == "." || spec.Name.Name == "_" {
			return ""
		}
		return spec.Name.Name
	}
	return pkg.Name()
}

func exportedSymbols(pkg *types.Package) []ImportedSymbol {
	scope := pkg.Scope()
	names := scope.Names()
	symbols := make([]ImportedSymbol, 0, len(names))
	for _, name := range names {
		if !ast.IsExported(name) {
			continue
		}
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
	return symbols
}

func objectKind(obj types.Object) string {
	switch obj.(type) {
	case *types.Func:
		return "func"
	case *types.TypeName:
		return "type"
	case *types.Const:
		return "const"
	case *types.Var:
		return "var"
	default:
		return "symbol"
	}
}
