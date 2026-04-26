package parse

import (
	"context"
	"go/parser"
	"go/scanner"
	"go/token"
)

type Diagnostic struct {
	URI     string
	Range   Range
	Message string
}

// SyntaxDiagnostics returns parser errors without requiring type information.
func SyntaxDiagnostics(ctx context.Context, filename string, content []byte) ([]Diagnostic, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	fset := token.NewFileSet()
	_, err := parser.ParseFile(fset, filename, content, parser.AllErrors|parser.SkipObjectResolution)
	if err == nil {
		return nil, nil
	}

	var diagnostics []Diagnostic
	if errors, ok := err.(scanner.ErrorList); ok {
		for _, parseErr := range errors {
			diagnostics = append(diagnostics, diagnosticFromPosition(filename, parseErr.Pos, parseErr.Msg))
		}
		return diagnostics, nil
	}
	return []Diagnostic{diagnosticFromPosition(filename, token.Position{Line: 1, Column: 1}, err.Error())}, nil
}

func diagnosticFromPosition(filename string, pos token.Position, message string) Diagnostic {
	if pos.Line <= 0 {
		pos.Line = 1
	}
	if pos.Column <= 0 {
		pos.Column = 1
	}
	start := Position{Line: pos.Line, Column: pos.Column}
	return Diagnostic{
		URI:     filename,
		Message: message,
		Range: Range{
			Start: start,
			End:   Position{Line: pos.Line, Column: pos.Column + 1},
		},
	}
}
