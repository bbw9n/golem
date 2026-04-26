package parse

import (
	"context"
	"testing"
)

func TestSyntaxDiagnosticsReportsParserErrors(t *testing.T) {
	got, err := SyntaxDiagnostics(context.Background(), "sample.go", []byte(`package sample

func Broken( {
}
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("SyntaxDiagnostics returned no diagnostics, want parser error")
	}
	if got[0].URI != "sample.go" {
		t.Fatalf("diagnostic URI = %q, want sample.go", got[0].URI)
	}
	if got[0].Range.Start.Line == 0 || got[0].Range.Start.Column == 0 {
		t.Fatalf("diagnostic range is not 1-based: %+v", got[0].Range)
	}
}

func TestSyntaxDiagnosticsReturnsEmptyForValidFile(t *testing.T) {
	got, err := SyntaxDiagnostics(context.Background(), "sample.go", []byte(`package sample

func OK() {}
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("SyntaxDiagnostics returned %+v, want none", got)
	}
}
