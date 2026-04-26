package parse

import (
	"context"
	"testing"
)

func TestIdentifierAt(t *testing.T) {
	source := []byte(`package sample

type Thing struct{}

func Use() {
	Thing{}
}
`)

	name, err := IdentifierAt(context.Background(), "sample.go", source, Position{Line: 6, Column: 2})
	if err != nil {
		t.Fatal(err)
	}
	if name != "Thing" {
		t.Fatalf("IdentifierAt() = %q, want Thing", name)
	}
}
