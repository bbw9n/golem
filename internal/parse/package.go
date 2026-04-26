package parse

import (
	"bufio"
	"bytes"
	"context"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"strings"
)

// PackageName returns the package clause name for content.
func PackageName(ctx context.Context, filename string, content []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, content, parser.PackageClauseOnly|parser.SkipObjectResolution)
	if err != nil && file == nil {
		return "", err
	}
	if file.Name == nil {
		return "", nil
	}
	return file.Name.Name, nil
}

// BuildConstraints returns build constraint lines from the leading file
// comments. Files without constraints return an empty slice.
func BuildConstraints(ctx context.Context, content []byte) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var constraints []string
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case strings.HasPrefix(line, "//go:build"):
			constraints = append(constraints, line)
		case strings.HasPrefix(line, "// +build"):
			constraints = append(constraints, line)
		case line == "" || strings.HasPrefix(line, "//"):
			continue
		default:
			return constraints, scanner.Err()
		}
	}
	return constraints, scanner.Err()
}

// ConstraintsSatisfied reports whether all expressions are satisfied by tag.
func ConstraintsSatisfied(lines []string, tag func(string) bool) (bool, error) {
	for _, line := range lines {
		expr, err := constraint.Parse(line)
		if err != nil {
			return false, err
		}
		if !expr.Eval(tag) {
			return false, nil
		}
	}
	return true, nil
}
