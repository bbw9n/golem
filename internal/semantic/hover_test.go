package semantic

import (
	"context"
	"strings"
	"testing"

	"github.com/bbw9n/golem/internal/parse"
)

func TestHoverAtReturnsLocalVariableType(t *testing.T) {
	hover, err := HoverAt(context.Background(), []File{{
		URI: "file:///sample.go",
		Content: []byte(`package sample

func Use() {
	count := 1
	_ = count
}
`),
	}}, "file:///sample.go", parse.Position{Line: 5, Column: 6})
	if err != nil {
		t.Fatal(err)
	}
	if hover == nil {
		t.Fatal("HoverAt returned nil")
	}
	if !strings.Contains(hover.Text, "count") || !strings.Contains(hover.Text, "int") {
		t.Fatalf("hover text = %q, want count int", hover.Text)
	}
}

func TestHoverAtReturnsCrossFileDeclarationType(t *testing.T) {
	hover, err := HoverAt(context.Background(), []File{
		{
			URI: "file:///def.go",
			Content: []byte(`package sample

type Thing struct{}
`),
		},
		{
			URI: "file:///use.go",
			Content: []byte(`package sample

func Use() {
	_ = Thing{}
}
`),
		},
	}, "file:///use.go", parse.Position{Line: 4, Column: 6})
	if err != nil {
		t.Fatal(err)
	}
	if hover == nil {
		t.Fatal("HoverAt returned nil")
	}
	if !strings.Contains(hover.Text, "Thing") {
		t.Fatalf("hover text = %q, want Thing", hover.Text)
	}
}

func TestTypeDiagnosticsReportsPackageLocalTypeErrors(t *testing.T) {
	got, err := TypeDiagnostics(context.Background(), []File{{
		URI: "file:///sample.go",
		Content: []byte(`package sample

func Use() {
	var count int = "nope"
	_ = count
}
`),
	}}, "file:///sample.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("TypeDiagnostics returned no diagnostics, want assignment type error")
	}
	if got[0].URI != "file:///sample.go" {
		t.Fatalf("diagnostic URI = %q, want sample.go", got[0].URI)
	}
	if !strings.Contains(got[0].Message, "string") || !strings.Contains(got[0].Message, "int") {
		t.Fatalf("diagnostic message = %q, want string/int mismatch", got[0].Message)
	}
}

func TestTypeDiagnosticsFiltersToTargetFile(t *testing.T) {
	got, err := TypeDiagnostics(context.Background(), []File{
		{
			URI: "file:///def.go",
			Content: []byte(`package sample

func Broken() {
	var count int = "nope"
	_ = count
}
`),
		},
		{
			URI: "file:///use.go",
			Content: []byte(`package sample

func Use() {}
`),
		},
	}, "file:///use.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("TypeDiagnostics returned %+v for target file, want none", got)
	}
}

func TestPackageSymbolsReturnsTypeAwareDetails(t *testing.T) {
	got, err := PackageSymbols(context.Background(), []File{{
		URI: "file:///sample.go",
		Content: []byte(`package sample

type Thing struct{}
const Answer = 42
func BuildThing() Thing { return Thing{} }
`),
	}}, "file:///sample.go")
	if err != nil {
		t.Fatal(err)
	}

	details := map[string]string{}
	for _, symbol := range got {
		details[symbol.Name] = symbol.Detail
	}
	if !strings.Contains(details["Thing"], "type") || !strings.Contains(details["Thing"], "Thing") {
		t.Fatalf("Thing detail = %q, want type detail", details["Thing"])
	}
	if !strings.Contains(details["BuildThing"], "func") || !strings.Contains(details["BuildThing"], "Thing") {
		t.Fatalf("BuildThing detail = %q, want function detail", details["BuildThing"])
	}
}
