package semantic

import (
	"context"
	"go/ast"
	"go/types"
	"sort"

	"github.com/bbw9n/golem/internal/parse"
)

type Reference struct {
	URI   string
	Range parse.Range
}

// ReferencesAt returns package-local references for the identifier at pos.
// Positions are 1-based. It matches references through go/types object identity,
// so shadowed identifiers with the same spelling are naturally excluded.
func ReferencesAt(ctx context.Context, files []File, targetURI string, pos parse.Position, includeDeclaration bool) ([]Reference, error) {
	checked, err := checkPackage(ctx, files, targetURI)
	if err != nil || checked.target == nil {
		return nil, err
	}

	ident := identAt(checked.fset, checked.target, pos)
	if ident == nil {
		return nil, nil
	}
	target := objectForIdent(checked.info, ident)
	if target == nil {
		return nil, nil
	}

	var refs []Reference
	for _, file := range checked.files {
		ast.Inspect(file, func(node ast.Node) bool {
			if err := ctx.Err(); err != nil {
				return false
			}
			candidate, ok := node.(*ast.Ident)
			if !ok || candidate.Name == "_" {
				return true
			}
			if checked.info.Defs[candidate] == target && !includeDeclaration {
				return true
			}
			if objectForIdent(checked.info, candidate) != target {
				return true
			}
			refs = append(refs, Reference{
				URI:   checked.fset.Position(candidate.Pos()).Filename,
				Range: identRange(checked.fset, candidate),
			})
			return true
		})
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	sort.Slice(refs, func(i, j int) bool {
		if refs[i].URI != refs[j].URI {
			return refs[i].URI < refs[j].URI
		}
		if refs[i].Range.Start.Line != refs[j].Range.Start.Line {
			return refs[i].Range.Start.Line < refs[j].Range.Start.Line
		}
		return refs[i].Range.Start.Column < refs[j].Range.Start.Column
	})
	return refs, nil
}

func objectForIdent(info *types.Info, ident *ast.Ident) types.Object {
	if info == nil || ident == nil {
		return nil
	}
	if obj := info.Uses[ident]; obj != nil {
		return obj
	}
	return info.Defs[ident]
}
