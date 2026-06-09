package semantic

import (
	"context"
	"testing"

	"github.com/bbw9n/golem/internal/parse"
)

func TestReferencesAtFindsLocalVariableUses(t *testing.T) {
	got, err := ReferencesAt(context.Background(), []File{{
		URI: "file:///sample.go",
		Content: []byte(`package sample

func Use() {
	count := 1
	_ = count
	{
		count := 2
		_ = count
	}
	_ = count
}
`),
	}}, "file:///sample.go", parse.Position{Line: 5, Column: 7}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("ReferencesAt returned %d refs, want 2: %+v", len(got), got)
	}
	if got[0].Range.Start.Line != 5 || got[1].Range.Start.Line != 10 {
		t.Fatalf("reference lines = %d, %d; want 5, 10", got[0].Range.Start.Line, got[1].Range.Start.Line)
	}
}

func TestReferencesAtCanIncludeDeclaration(t *testing.T) {
	got, err := ReferencesAt(context.Background(), []File{{
		URI: "file:///sample.go",
		Content: []byte(`package sample

func Use() {
	count := 1
	_ = count
}
`),
	}}, "file:///sample.go", parse.Position{Line: 5, Column: 7}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("ReferencesAt returned %d refs, want declaration and use: %+v", len(got), got)
	}
	if got[0].Range.Start.Line != 4 || got[1].Range.Start.Line != 5 {
		t.Fatalf("reference lines = %d, %d; want 4, 5", got[0].Range.Start.Line, got[1].Range.Start.Line)
	}
}

func TestReferencesAtFindsCrossFileTypeReferences(t *testing.T) {
	got, err := ReferencesAt(context.Background(), []File{
		{
			URI: "file:///def.go",
			Content: []byte(`package sample

type Thing struct{}
`),
		},
		{
			URI: "file:///use.go",
			Content: []byte(`package sample

func Build() Thing {
	return Thing{}
}
`),
		},
	}, "file:///use.go", parse.Position{Line: 3, Column: 15}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("ReferencesAt returned %d refs, want 3: %+v", len(got), got)
	}
	if got[0].URI != "file:///def.go" || got[0].Range.Start.Line != 3 {
		t.Fatalf("first reference = %+v, want declaration in def.go:3", got[0])
	}
}
