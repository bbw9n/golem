package parse

import (
	"context"
	"reflect"
	"testing"
)

func TestDeclarations(t *testing.T) {
	source := []byte(`package sample

const Answer = 42

type Thing struct{}

func Do() {}

func (Thing) Method() {}
`)

	decls, err := Declarations(context.Background(), "sample.go", source)
	if err != nil {
		t.Fatal(err)
	}

	want := []struct {
		name string
		kind DeclKind
	}{
		{"Answer", DeclConst},
		{"Thing", DeclType},
		{"Do", DeclFunc},
		{"Method", DeclMethod},
	}
	if len(decls) != len(want) {
		t.Fatalf("len(decls) = %d, want %d", len(decls), len(want))
	}
	for i, item := range want {
		if decls[i].Name != item.name || decls[i].Kind != item.kind {
			t.Fatalf("decls[%d] = (%q, %q), want (%q, %q)", i, decls[i].Name, decls[i].Kind, item.name, item.kind)
		}
	}
}

func TestDeclarationsIgnoreFunctionBodyChanges(t *testing.T) {
	first := []byte(`package sample

func Do(value int) int {
	return value
}
`)
	second := []byte(`package sample

func Do(value int) int {
	value++
	return value * 2
}
`)

	firstDecls, err := Declarations(context.Background(), "sample.go", first)
	if err != nil {
		t.Fatal(err)
	}
	secondDecls, err := Declarations(context.Background(), "sample.go", second)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(firstDecls, secondDecls) {
		t.Fatalf("declarations changed after body-only edit:\nfirst: %#v\nsecond: %#v", firstDecls, secondDecls)
	}
}
