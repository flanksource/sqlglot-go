package analysis

import (
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
)

const (
	Procedure = "procedure"
	Function  = "function"
)

// The modes a table or column is accessed in.
const (
	ModeRead  = "read"
	ModeWrite = "write"
)

// access walks a parsed statement and records one fact per table, column and
// procedure it touches. Facts are buffered per statement and flushed as
// writes, then table reads and calls, then columns; each table and column
// fact is recorded once per mode for the whole input.
type access struct {
	root    *sqlglot.Expression
	result  *Result
	c       converter
	ctes    map[string]*derivedQuery
	targets map[*sqlglot.Expression]bool
	// operationOrder are the ORDER BY clauses their SELECT leaves to the set
	// operation it is the last arm of.
	operationOrder map[*sqlglot.Expression]bool
	sourced        map[*sqlglot.Expression]bool
	seen           map[string]bool
	primaryOf      *sqlglot.Expression
	primary        *Event

	// tables is the record of each table fact, by its once key, so a filter
	// found later in the statement reaches the record of its table.
	tables map[string]*Event
	// filters are the literal filters of each table record, in the order they
	// are found, and parameters its parameter filters; filterSeen keeps each
	// column/value pair once per record.

	filterSeen map[string]bool
	// inFilter is set while a WHERE or JOIN ON condition is walked, and
	// cleared again under a nested query, NOT, CASE or IIF.
	inFilter bool
	// tableVars are the rows inserted into each table variable, passed on by
	// an EXEC that names one.
	tableVars tableVariables

	writes, reads, columns []*Event
	unknown                []UnknownColumn
	body                   []*Event
}

func newAccess(c converter, root *sqlglot.Expression) *access {
	a := &access{root: root, c: c, ctes: map[string]*derivedQuery{}, targets: map[*sqlglot.Expression]bool{}, operationOrder: map[*sqlglot.Expression]bool{},
		sourced: map[*sqlglot.Expression]bool{}, seen: map[string]bool{}, tables: map[string]*Event{},
		filterSeen: map[string]bool{}, tableVars: tableVariables{}}
	if root.Class == "Select" {
		a.primaryOf = child(root, "from_").This()
	}
	return a
}

// statement dispatches one statement of the input; Block and IfBlock recurse
// into theirs.
func (a *access) statement(e *sqlglot.Expression) error {
	var err error
	switch e.Class {
	case "Block":
		for _, item := range children(e) {
			if item.Class == "EndStatement" {
				continue
			}
			if err := a.statement(item); err != nil {
				return err
			}
		}
		return nil
	case "IfBlock":
		return a.ifBlock(e)
	case "Declare":
		a.tableVars.declare(e)
		err = a.walk(e, nil)
	case "Select", "Union", "Intersect", "Except", "Subquery", "Set":
		err = a.walk(e, nil)
	case "Execute", "ExecuteSql":
		err = a.execute(e)
	case "Insert":
		err = a.insert(e)
	case "Update":
		err = a.update(e)
	case "Delete":
		err = a.delete(e)
	case "Merge":
		err = a.merge(e)
	default:
		return &UnsupportedSQLError{Class: e.Class}
	}
	if err != nil {
		return err
	}
	a.flush()
	return nil
}

func (a *access) ifBlock(e *sqlglot.Expression) error {
	if err := a.walk(e.This(), nil); err != nil {
		return err
	}
	a.flush()
	for _, key := range []string{"true", "false"} {
		if branch := child(e, key); branch != nil {
			if err := a.statement(branch); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *access) flush() {
	if a.primary != nil && len(a.reads) > 0 && a.reads[0] != a.primary {
		for i, stmt := range a.reads {
			if stmt == a.primary {
				a.reads = append([]*Event{stmt}, append(a.reads[:i:i], a.reads[i+1:]...)...)
				break
			}
		}
	}
	a.body = append(a.body, a.writes...)
	a.body = append(a.body, a.reads...)
	a.body = append(a.body, a.columns...)
	if a.primary == nil && len(a.writes) > 0 {
		a.primary = a.writes[0]
	}
	a.writes, a.reads, a.columns = nil, nil, nil
}

func (a *access) once(mode, kind string, ref *Reference) bool {
	key := factKey(mode, kind, ref)
	if a.seen[key] {
		return false
	}
	a.seen[key] = true
	return true
}

func factKey(mode, kind string, ref *Reference) string {
	return strings.ToLower(strings.Join([]string{mode, kind, ref.Module, ref.Package, ref.Type, ref.Field}, "\x00"))
}

func (a *access) record(mode string, ref *Reference) *Event {
	return &Event{Mode: mode, Ref: *ref}
}

func (a *access) table(mode string, ref tableRef, node *sqlglot.Expression) {
	nodeRef := ref.tableNode()
	if !a.once(mode, "table", nodeRef) {
		return
	}
	stmt := a.record(mode, nodeRef)
	a.tables[factKey(mode, "table", nodeRef)] = stmt
	if node != nil && node == a.primaryOf {
		a.primary = stmt
	}
	if mode == ModeWrite {
		a.writes = append(a.writes, stmt)
	} else {
		a.reads = append(a.reads, stmt)
	}
}

func (a *access) column(mode string, ref tableRef, name string) {
	nodeRef := ref.columnNode(name)
	if a.once(mode, "column", nodeRef) {
		a.columns = append(a.columns, a.record(mode, nodeRef))
	}
}

// call records a call to a stored procedure or function; recordType says
// which (Procedure, Function).
func (a *access) call(recordType string, ref tableRef, args []*Argument) {
	a.reads = append(a.reads, &Event{Mode: recordType, Ref: Reference{Module: ref.catalog, Package: ref.schema, Type: ref.name, NodeType: "function"}, Arguments: args})
}

func (a *access) readColumn(col *sqlglot.Expression, s *scope) {
	if a.reserved(col) {
		return
	}
	if ref, name, ok := s.resolve(col); ok {
		a.column(ModeRead, ref, name)
		return
	}
	a.unheld(col, s)
}

// reserved is a word that stands where a column may and names none: DEFAULT, and
// T-SQL's $action, $identity and $rowguid.
func (a *access) reserved(col *sqlglot.Expression) bool {
	if quoted, _ := col.This().Args["quoted"].(bool); quoted || child(col, "table") != nil {
		return false
	}
	return strings.EqualFold(col.Name(), "DEFAULT") || a.c.dialect == "tsql" && strings.HasPrefix(col.Name(), "$")
}

// unheld records an unqualified column no table in reach holds. A dialect other
// than T-SQL lets GROUP BY and HAVING name an item of the select list.
func (a *access) unheld(col *sqlglot.Expression, s *scope) {
	name := col.Name()
	if s == nil || s.columns == nil || name == "" || child(col, "table") != nil {
		return
	}
	if s.outputs[strings.ToLower(name)] && (s.inOrder || a.c.dialect != "tsql") {
		return
	}
	searched := s.holder(name).searched
	if len(searched) == 0 {
		return
	}
	column := UnknownColumn{Column: name}
	key := []string{"unknown", strings.ToLower(name)}
	for _, table := range searched {
		ref := *table.tableNode()
		if slices.Contains(column.Tables, ref) {
			continue
		}
		column.Tables = append(column.Tables, ref)
		key = append(key, factKey("", "", &ref))
	}
	if at := strings.Join(key, "\x00"); !a.seen[at] {
		a.seen[at] = true
		a.unknown = append(a.unknown, column)
	}
}

// writeColumn records an assigned column: a qualified one resolves through the
// scope, an unqualified one belongs to the statement's target.
func (a *access) writeColumn(col *sqlglot.Expression, s *scope, target *source) {
	if child(col, "table") != nil {
		if ref, name, ok := s.resolve(col); ok {
			a.column(ModeWrite, ref, name)
		}
		return
	}
	if ref, name, ok := target.column(col.Name()); ok && name != "" {
		a.column(ModeWrite, ref, name)
	}
}
