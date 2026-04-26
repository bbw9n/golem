package parse

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
)

// IdentifierAt returns the identifier at pos, if any. Positions are 1-based.
func IdentifierAt(ctx context.Context, filename string, content []byte, pos Position) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, content, parser.SkipObjectResolution)
	if err != nil && file == nil {
		return "", err
	}

	var name string
	ast.Inspect(file, func(node ast.Node) bool {
		if name != "" {
			return false
		}
		ident, ok := node.(*ast.Ident)
		if !ok || ident.Name == "_" {
			return true
		}
		if containsPosition(fset, ident, pos) {
			name = ident.Name
			return false
		}
		return true
	})
	return name, nil
}

func containsPosition(fset *token.FileSet, node ast.Node, pos Position) bool {
	start := toPosition(fset.Position(node.Pos()))
	end := toPosition(fset.Position(node.End()))
	if beforePosition(pos, start) {
		return false
	}
	return beforePosition(pos, end)
}

func beforePosition(a, b Position) bool {
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	return a.Column < b.Column
}
