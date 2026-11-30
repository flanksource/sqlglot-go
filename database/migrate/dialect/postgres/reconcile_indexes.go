package postgres

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"ariga.io/atlas/sql/schema"
	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

const indexColumnDef = `SELECT pg_get_indexdef($1::regclass, $2, true)`

// reconcileIndexes spells a desired index expression like the live one when
// PostgreSQL renders both to the same definition. PostgreSQL stores an
// expression from its parse tree, so (body ->> 'kind') reads back as
// (body ->> 'kind'::text) and Atlas, which compares the texts, would drop and
// re-create the index on every apply — and the rebuilt index reads back with
// the cast again, so the unit's postcondition fails. The desired expressions
// are normalised by building the index on a scratch copy of the table inside a
// transaction that is always rolled back.
func reconcileIndexes(ctx context.Context, q engine.Querier, live, desired *schema.Table) (bool, error) {
	var candidates []*schema.Index
	for _, di := range desired.Indexes {
		if li, ok := live.Index(di.Name); ok && di.Name != "" && expressionsDiffer(li, di) {
			candidates = append(candidates, di)
		}
	}
	if len(candidates) == 0 {
		return false, nil
	}
	table := atlasdriver.QuoteIdent(live.Schema.Name) + "." + atlasdriver.QuoteIdent(live.Name)
	changed := false
	err := withScratch(ctx, q, func(tx engine.Querier) error {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("CREATE TEMP TABLE %s (LIKE %s)", scratchTable, table)); err != nil {
			return fmt.Errorf("copy %s to normalize its indexes: %w", table, err)
		}
		for i, di := range candidates {
			li, _ := live.Index(di.Name)
			same, err := sameIndexExpressions(ctx, tx, fmt.Sprintf("sqlglot_index_scratch_%d", i), atlasdriver.QuoteIdent(live.Schema.Name)+"."+atlasdriver.QuoteIdent(li.Name), di)
			if err != nil {
				return fmt.Errorf("normalize index %s on %s: %w", di.Name, table, err)
			}
			if same {
				for k, part := range orderedParts(di) {
					if part.X != nil {
						part.X = orderedParts(li)[k].X
					}
				}
				changed = true
			}
		}
		return nil
	})
	return changed, err
}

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

// sameIndexExpressions builds the desired key on the scratch table and
// compares each expression as PostgreSQL prints it with the live index's.
func sameIndexExpressions(ctx context.Context, tx engine.Querier, scratchIndex, liveIndex string, desired *schema.Index) (bool, error) {
	parts := orderedParts(desired)
	keys := make([]string, len(parts))
	for k, part := range parts {
		if part.C != nil {
			keys[k] = atlasdriver.QuoteIdent(part.C.Name)
		} else {
			keys[k] = "(" + exprText(part.X) + ")"
		}
	}
	create := fmt.Sprintf("CREATE INDEX %s ON pg_temp.%s (%s)", atlasdriver.QuoteIdent(scratchIndex), scratchTable, strings.Join(keys, ", "))
	if _, err := tx.ExecContext(ctx, create); err != nil {
		return false, err
	}
	for k, part := range parts {
		if part.X == nil {
			continue
		}
		var normalized, current string
		if err := tx.QueryRowContext(ctx, indexColumnDef, "pg_temp."+atlasdriver.QuoteIdent(scratchIndex), k+1).Scan(&normalized); err != nil {
			return false, fmt.Errorf("read normalized expression %d: %w", k+1, err)
		}
		if err := tx.QueryRowContext(ctx, indexColumnDef, liveIndex, k+1).Scan(&current); err != nil {
			return false, fmt.Errorf("read live expression %d: %w", k+1, err)
		}
		if normalized != current {
			return false, nil
		}
	}
	return true, nil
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
