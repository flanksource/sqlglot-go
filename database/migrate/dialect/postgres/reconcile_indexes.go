package postgres

import (
	"fmt"
	"slices"

	"ariga.io/atlas/sql/schema"
)

const indexColumnDef = `SELECT pg_get_indexdef($1::regclass, $2, true)`

// expressionsDiffer reports whether two indexes line up part for part (the
// same columns where both name one, an expression where both have one) and
// differ only in the text of an expression. Any other difference is a real
// change and is left to the diff.
func expressionsDiffer(live, desired *schema.Index) bool {
	lp, dp := orderedParts(live), orderedParts(desired)
	if len(lp) != len(dp) {
		return false
	}
	differ := false
	for k := range lp {
		switch {
		case lp[k].C != nil && dp[k].C != nil:
			if lp[k].C.Name != dp[k].C.Name {
				return false
			}
		case lp[k].X != nil && dp[k].X != nil:
			differ = differ || exprText(lp[k].X) != exprText(dp[k].X)
		default:
			return false
		}
	}
	return differ
}

// orderedParts is the index's key parts in key order, without reordering the
// index's own slice.
func orderedParts(idx *schema.Index) []*schema.IndexPart {
	parts := slices.Clone(idx.Parts)
	slices.SortStableFunc(parts, func(a, b *schema.IndexPart) int { return a.SeqNo - b.SeqNo })
	return parts
}

func exprText(x schema.Expr) string {
	if raw, ok := x.(*schema.RawExpr); ok {
		return raw.X
	}
	panic(fmt.Sprintf("postgres: index expression of unexpected type %T", x))
}
