package analysis

import (
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
)

// tableRef is a real table as written: catalog (database), schema and name.
// A table registered as a FROM item or DML target also carries the mode the
// statement accesses it with, so a column resolved to it names its record.
type tableRef struct{ catalog, schema, name, mode string }

func (t tableRef) tableNode() *Reference {
	return &Reference{Module: t.catalog, Package: t.schema, Type: t.name, NodeType: "table"}
}

func (t tableRef) columnNode(column string) *Reference {
	return &Reference{Module: t.catalog, Package: t.schema, Type: t.name, Field: column, NodeType: "column"}
}

// source is one entry of a query's FROM clause. A real table resolves every
// column to itself; a derived table (subquery or CTE) resolves only the output
// columns that are plain columns of its own sources; a local source (table
// variable, temp table, VALUES, table-valued function) resolves nothing.
// None resolves a column its PIVOT or UNPIVOT made (made, lower-cased).
type source struct {
	table   *tableRef
	derived *derivedQuery
	made    map[string]bool
}

type derivedQuery struct {
	query *sqlglot.Expression
	scope *scope
}

// scope is one SELECT level (or one DML statement): the sources its columns
// may name, by alias, and the enclosing scope correlated columns fall back to.
type scope struct {
	parent  *scope
	sources map[string]*source
	order   []*source
	// outputs are the select-list aliases, which ORDER BY may name instead of
	// a column; inOrder is set while ORDER BY is walked.
	outputs map[string]bool
	inOrder bool
	// columns, when set (WithColumns), says which tables hold a column, so an
	// unqualified column of a scope with several sources resolves.
	columns Columns
}

func (a *access) newScope(parent *scope) *scope {
	return &scope{parent: parent, sources: map[string]*source{}, outputs: map[string]bool{}, columns: a.c.columns}
}

func (s *scope) add(alias string, src *source) {
	s.sources[strings.ToLower(alias)] = src
	s.order = append(s.order, src)
}

// resolve finds the table and column a Column node names. A qualified column
// is looked up by its qualifier here and then in enclosing scopes; an
// unqualified one by the columns its sources hold with WithColumns (holder),
// else only when exactly one source is in scope.
func (s *scope) resolve(col *sqlglot.Expression) (tableRef, string, bool) {
	name := col.Name()
	if s == nil || name == "" {
		return tableRef{}, "", false
	}
	if qualifier := child(col, "table").Name(); qualifier != "" {
		for sc := s; sc != nil; sc = sc.parent {
			if src, ok := sc.sources[strings.ToLower(qualifier)]; ok {
				return src.column(name)
			}
		}
		return tableRef{}, "", false
	}
	if s.inOrder && s.outputs[strings.ToLower(name)] {
		return tableRef{}, "", false
	}
	if s.columns != nil {
		found := s.holder(name)
		return found.table, found.column, found.ok
	}
	if len(s.order) != 1 {
		return tableRef{}, "", false
	}
	return s.order[0].column(name)
}

// holding is the table an unqualified column belongs to when ok. Otherwise
// searched are the tables looked in, when every source in reach is a described
// table and none holds the column; it is empty when several do or a source may.
type holding struct {
	table    tableRef
	column   string
	ok       bool
	searched []tableRef
}

// holder resolves an unqualified column by the columns its sources hold, as
// SQL Server binds it: in the innermost scope where a source holds it, which
// must be the only source there that does. A scope whose sources are all
// known and none holds it passes the column to the enclosing scope (a
// correlated column). A source Columns does not describe (a table it does not
// know, a local source, a derived table's computed output) may hold anything:
// it takes the column only as its scope's sole source, as without Columns,
// and otherwise leaves the column unresolved rather than guessing.
func (s *scope) holder(name string) holding {
	var searched []tableRef
	for sc := s; sc != nil; sc = sc.parent {
		var found holding
		held, unknown := 0, 0
		for _, src := range sc.order {
			r, c, ok := src.column(name)
			if !ok {
				unknown++
				continue
			}
			holds, known := sc.columns.Holds(r.catalog, r.schema, r.name, c)
			switch {
			case !known:
				unknown++
			case holds:
				found, held = holding{table: r, column: c, ok: true}, held+1
			case src.table == nil:
				unknown++
			default:
				searched = append(searched, r)
			}
		}
		switch {
		case held == 1:
			return found
		case held > 1:
			return holding{}
		case unknown == 1 && len(sc.order) == 1:
			ref, column, ok := sc.order[0].column(name)
			return holding{table: ref, column: column, ok: ok}
		case unknown > 0:
			return holding{}
		}
	}
	return holding{searched: searched}
}

func (src *source) column(name string) (tableRef, string, bool) {
	switch {
	case src.made[strings.ToLower(name)]:
		return tableRef{}, "", false
	case src.table != nil:
		return *src.table, name, true
	case src.derived != nil:
		return src.derived.output(name)
	}
	return tableRef{}, "", false
}

// output resolves a derived table's output column through to its underlying
// table when the select-list item is a plain column (optionally aliased), or
// when the query is `SELECT *` over a single source. Anything computed stays
// attributed to the derived source and is omitted.
func (d *derivedQuery) output(name string) (tableRef, string, bool) {
	if d.query == nil || d.query.Class != "Select" {
		return tableRef{}, "", false
	}
	star := false
	for _, item := range children(d.query) {
		switch {
		case item.Class == "Star":
			star = true
		case item.Class == "Alias" && strings.EqualFold(child(item, "alias").Name(), name):
			if inner := item.This(); inner.Class == "Column" {
				return d.scope.resolve(inner)
			}
			return tableRef{}, "", false
		case item.Class == "Column" && strings.EqualFold(item.Name(), name):
			return d.scope.resolve(item)
		}
	}
	if star && len(d.scope.order) == 1 {
		return d.scope.order[0].column(name)
	}
	return tableRef{}, "", false
}

// tableRefOf reads the name parts of a Table node whose name is an
// identifier: `t`, `s.t`, `db.s.t`, or the four-part `srv.db.s.t` sqlglot
// keeps as a Dot.
func tableRefOf(table *sqlglot.Expression) (tableRef, bool) {
	ref := tableRef{catalog: child(table, "catalog").Name(), schema: child(table, "db").Name()}
	this := table.This()
	switch {
	case this == nil:
		return ref, false
	case this.Class == "Identifier":
		ref.name = this.Name()
	case this.Class == "Dot":
		ref.catalog, ref.schema, ref.name = ref.schema, this.Name(), child(this, "expression").Name()
	default:
		return ref, false
	}
	return ref, ref.name != ""
}

// aliasOf is the name a FROM item is referred to by: its alias, or else its
// own name.
func aliasOf(item *sqlglot.Expression) string {
	if alias := child(item, "alias"); alias != nil {
		return alias.Name()
	}
	if ref, ok := tableRefOf(item); ok {
		return ref.name
	}
	return ""
}
