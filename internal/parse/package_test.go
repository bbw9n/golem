package parse

import (
	"context"
	"testing"
)

func TestPackageName(t *testing.T) {
	name, err := PackageName(context.Background(), "sample.go", []byte("package sample\n"))
	if err != nil {
		t.Fatal(err)
	}
	if name != "sample" {
		t.Fatalf("PackageName() = %q, want sample", name)
	}
}

func TestBuildConstraints(t *testing.T) {
	got, err := BuildConstraints(context.Background(), []byte(`// Copyright
//go:build linux && integration

package sample
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "//go:build linux && integration" {
		t.Fatalf("BuildConstraints() = %#v, want linux expression", got)
	}
}

func TestBuildConstraintsLegacyPlusBuild(t *testing.T) {
	got, err := BuildConstraints(context.Background(), []byte(`// +build linux,integration

package sample
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "// +build linux,integration" {
		t.Fatalf("BuildConstraints() = %#v, want legacy build expression", got)
	}
}

func TestConstraintsSatisfied(t *testing.T) {
	ok, err := ConstraintsSatisfied([]string{"//go:build linux && integration"}, func(tag string) bool {
		return tag == "linux" || tag == "integration"
	})
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("ConstraintsSatisfied() = false, want true")
	}

	ok, err = ConstraintsSatisfied([]string{"// +build linux,integration"}, func(tag string) bool {
		return tag == "linux"
	})
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("ConstraintsSatisfied() = true, want false")
	}
}
