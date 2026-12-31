package analysis

import (
	"maps"
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
)

// pivoted replaces the FROM item s added last by what its PIVOT and UNPIVOT
// clauses make of it, under the alias of the clause. Each clause reads its
// columns from the item alone, never from a table joined to it.
func (a *access) pivoted(item *sqlglot.Expression, s *scope) error {
	pivots := list(item, "pivots")
	if len(pivots) == 0 {
		return nil
	}
	name, src := aliasOf(item), s.order[len(s.order)-1]
	delete(s.sources, strings.ToLower(name))
	s.order = s.order[:len(s.order)-1]
	for _, pivot := range pivots {
		inner := a.newScope(nil)
		inner.add(name, src)
		for _, read := range pivotReads(pivot) {
			if err := a.walk(read, inner); err != nil {
				return err
			}
		}
		reshaped := *src
		reshaped.made = maps.Clone(src.made)
		if reshaped.made == nil {
			reshaped.made = map[string]bool{}
		}
		for _, column := range pivotMakes(pivot) {
			reshaped.made[strings.ToLower(column.Name())] = true
		}
		src = &reshaped
		if alias := child(pivot, "alias"); alias != nil {
			name = alias.Name()
		}
	}
	s.add(name, src)
	return nil
}

// pivotReads are the expressions a clause reads its source by: the columns an
// UNPIVOT turns into rows, or a PIVOT's aggregates, the column it spreads and
// those it groups by.
func pivotReads(pivot *sqlglot.Expression) []*sqlglot.Expression {
	var reads []*sqlglot.Expression
	if !unpivots(pivot) {
		reads = append(reads, children(pivot)...)
	}
	for _, field := range list(pivot, "fields") {
		if unpivots(pivot) {
			reads = append(reads, children(field)...)
		} else {
			reads = append(reads, field.This())
		}
	}
	return append(reads, child(pivot, "group"))
}

// pivotMakes are the names of the columns a clause adds, which no table holds:
// an UNPIVOT's value and name columns, or one per value a PIVOT spreads.
func pivotMakes(pivot *sqlglot.Expression) []*sqlglot.Expression {
	if !unpivots(pivot) {
		return list(pivot, "columns")
	}
	var makes []*sqlglot.Expression
	for _, value := range children(pivot) {
		makes = append(makes, value.FindAll("Identifier")...)
	}
	for _, field := range list(pivot, "fields") {
		makes = append(makes, field.This().FindAll("Identifier")...)
	}
	return makes
}

func unpivots(pivot *sqlglot.Expression) bool {
	unpivot, _ := pivot.Args["unpivot"].(bool)
	return unpivot
}
