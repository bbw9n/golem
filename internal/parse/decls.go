package parse

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
)

type DeclKind string

const (
	DeclFunc   DeclKind = "func"
	DeclMethod DeclKind = "method"
	DeclType   DeclKind = "type"
	DeclConst  DeclKind = "const"
	DeclVar    DeclKind = "var"
)

type Position struct {
	Line   int
	Column int
}

type Range struct {
	Start Position
	End   Position
}

type Decl struct {
	URI            string
	Name           string
	Detail         string
	Receiver       string
	Kind           DeclKind
	Range          Range
	SelectionRange Range
}

// Declarations returns top-level declarations suitable for document symbols.
func Declarations(ctx context.Context, filename string, content []byte) ([]Decl, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, content, parser.SkipObjectResolution)
	if err != nil && file == nil {
		return nil, err
	}

	var decls []Decl
	for _, decl := range file.Decls {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			kind := DeclFunc
			detail := ""
			receiver := ""
			if decl.Recv != nil {
				kind = DeclMethod
				detail = "method"
				receiver = receiverTypeName(decl.Recv)
			}
			decls = append(decls, Decl{
				URI:            filename,
				Name:           decl.Name.Name,
				Detail:         detail,
				Receiver:       receiver,
				Kind:           kind,
				Range:          funcSignatureRange(fset, decl),
				SelectionRange: identRange(fset, decl.Name),
			})
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				decls = append(decls, specDecls(fset, decl, spec)...)
			}
		}
	}
	return decls, nil
}

func receiverTypeName(recv *ast.FieldList) string {
	if recv == nil || len(recv.List) == 0 {
		return ""
	}
	return baseTypeName(recv.List[0].Type)
}

func baseTypeName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Name
	case *ast.StarExpr:
		return baseTypeName(expr.X)
	case *ast.IndexExpr:
		return baseTypeName(expr.X)
	case *ast.IndexListExpr:
		return baseTypeName(expr.X)
	case *ast.SelectorExpr:
		return expr.Sel.Name
	default:
		return ""
	}
}

func specDecls(fset *token.FileSet, parent *ast.GenDecl, spec ast.Spec) []Decl {
	switch spec := spec.(type) {
	case *ast.TypeSpec:
		return []Decl{{
			URI:            fset.Position(spec.Pos()).Filename,
			Name:           spec.Name.Name,
			Kind:           DeclType,
			Range:          nodeRange(fset, parent),
			SelectionRange: identRange(fset, spec.Name),
		}}
	case *ast.ValueSpec:
		kind := DeclVar
		if parent.Tok == token.CONST {
			kind = DeclConst
		}
		decls := make([]Decl, 0, len(spec.Names))
		for _, name := range spec.Names {
			decls = append(decls, Decl{
				URI:            fset.Position(name.Pos()).Filename,
				Name:           name.Name,
				Kind:           kind,
				Range:          nodeRange(fset, parent),
				SelectionRange: identRange(fset, name),
			})
		}
		return decls
	default:
		return nil
	}
}

func nodeRange(fset *token.FileSet, node ast.Node) Range {
	return Range{
		Start: toPosition(fset.Position(node.Pos())),
		End:   toPosition(fset.Position(node.End())),
	}
}

func funcSignatureRange(fset *token.FileSet, decl *ast.FuncDecl) Range {
	end := decl.End()
	if decl.Body != nil {
		end = decl.Type.End()
	}
	return Range{
		Start: toPosition(fset.Position(decl.Pos())),
		End:   toPosition(fset.Position(end)),
	}
}

func identRange(fset *token.FileSet, ident *ast.Ident) Range {
	return Range{
		Start: toPosition(fset.Position(ident.Pos())),
		End:   toPosition(fset.Position(ident.End())),
	}
}

func toPosition(pos token.Position) Position {
	return Position{
		Line:   pos.Line,
		Column: pos.Column,
	}
}
