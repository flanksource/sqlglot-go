package pgview

import (
	"strconv"
	"strings"

	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/sqlglot"
)

type normalizer struct {
	catalog Catalog
	local   scope
	outer   scope
	renames map[string]string
}

func (n normalizer) resolve(col *expr) (string, string) {
	q := child(col, "table").Name()
	var source, typ string
	sources := n.local
	if _, ok := sources[q]; q != "" && !ok {
		sources = n.outer
	}
	for name, cols := range sources {
		if q != "" && name != q {
			continue
		}
		if len(cols) == 0 {
			return "", ""
		}
		for _, c := range cols {
			if c.Name != col.Name() {
				continue
			}
			if source != "" {
				return "", ""
			}
			source = name
			typ, _, _ = strings.Cut(c.Type, "(")
			if typ == "character varying" {
				typ = "varchar"
			}
		}
	}
	return source, typ
}

func castType(e *expr) string {
	t := child(e, "to")
	if t == nil {
		return ""
	}
	kind, _ := t.Args["this"].(sqlglot.DataTypeKind)
	switch kind {
	case "INT":
		return "integer"
	case "DECIMAL":
		return "numeric"
	case "USER-DEFINED":
		return child(t, "kind").Name()
	case "ARRAY":
		if v := expressions(t); len(v) == 1 && v[0].Args["this"] == sqlglot.DataTypeKind("TEXT") {
			return "text[]"
		}
		return ""
	}
	return strings.ToLower(string(kind))
}

// Only infer types needed to identify implicit casts. An unknown type is not
// evidence for removing a cast.
func (n normalizer) typ(e *expr) string {
	if e == nil {
		return ""
	}
	switch e.Class {
	case "Alias", "Filter", "Paren", "Max", "Min", "Coalesce", "Greatest", "Least":
		return n.typ(e.This())
	case "Column":
		_, t := n.resolve(e)
		return t
	case "Anonymous":
		return n.catalog.Functions[migrate.Name{Schema: n.catalog.DefaultSchema, Name: e.Name()}]
	case "Cast":
		return castType(e)
	case "Literal":
		if e.Args["is_string"] == false {
			if _, err := strconv.ParseInt(e.Name(), 10, 32); err == nil {
				return "integer"
			}
		}
	case "Count":
		return "bigint"
	case "Extract":
		return "numeric"
	case "Case":
		return n.caseType(e)
	case "Upper", "Lower", "Trim", "JSONExtractScalar", "JSONBExtractScalar":
		return "text"
	case "Sum":
		switch n.typ(e.This()) {
		case "integer", "smallint":
			return "bigint"
		case "bigint", "numeric":
			return "numeric"
		}
	case "Add", "Sub", "Mul", "Div":
		a, b := n.typ(e.This()), n.typ(child(e, "expression"))
		if a == b {
			return a
		}
		if a == "integer" && (b == "bigint" || b == "numeric") {
			return b
		}
		if b == "integer" && (a == "bigint" || a == "numeric") {
			return a
		}
	}
	return ""
}

func implicit(e *expr, target string) *expr {
	if e == nil || e.Class != "Cast" || target == "" || castType(e) != target || (target != "text[]" && len(expressions(child(e, "to"))) != 0) {
		return e
	}
	v := e.This()
	if v.Class == "Null" {
		return v
	}
	if v.Class == "Literal" {
		if v.Args["is_string"] == true {
			return v
		}
		if _, err := strconv.ParseInt(v.Name(), 10, 32); err == nil && (target == "numeric" || target == "bigint") {
			return v
		}
	}
	return e
}

// Rebuild parentheses from operator nesting, not from the source spelling.
// Thus a-(b-c) stays distinct from (a-b)-c.
func (n normalizer) rewrite(e *expr) *expr {
	if e == nil {
		return nil
	}
	if e.Class == "Paren" {
		return n.rewrite(e.This())
	}
	if e.Class == "With" || e.Class == "Union" {
		return e
	}
	if e.Class == "EQ" {
		if a := child(e, "expression"); a != nil && a.Class == "Any" && a.This() != nil && a.This().Class == "Paren" && a.This().This().Class == "Array" && len(expressions(a.This().This())) > 1 {
			e = sqlglot.New("In", sqlglot.Arg{Key: "this", Value: e.This()}, sqlglot.Arg{Key: "expressions", Value: expressions(a.This().This())})
		}
	}
	for _, k := range e.Keys {
		switch v := e.Args[k].(type) {
		case *expr:
			if v.Class != "Select" {
				e.Set(k, n.rewrite(v))
			}
		case []*expr:
			for i, x := range v {
				if x != nil && x.Class != "Select" {
					v[i] = n.rewrite(x)
				}
			}
			e.Set(k, v)
		}
	}
	l, r := e.This(), child(e, "expression")
	switch e.Class {
	case "Ordered":
		if e.Args["desc"] == false {
			e.Set("desc", nil)
		}
	case "Column":
		if q := n.renames[child(e, "table").Name()]; q != "" {
			e.Set("table", identifier(q))
		}
		if e.Args["db"] == nil && !inOrder(e) {
			if name, _ := n.resolve(e); name != "" {
				e.Set("table", identifier(name))
			}
		}
	case "Dot":
		if l.Name() == n.catalog.DefaultSchema && r.Class == "Anonymous" && n.typ(r) != "" {
			return r
		}
	case "Cast":
		if l.Class == "Column" && castType(e) == "text" && n.typ(l) == "text" {
			return l
		}
		if (l.Class == "Literal" && n.typ(l) == "integer" && castType(e) == "integer") || (castType(e) == "bigint" && (l.Class == "Count" || l.Class == "Filter" && l.This().Class == "Count")) {
			return l
		}
	case "Alias":
		if l.Class == "Count" && child(e, "alias").Name() == "count" {
			return l
		}
	case "ConcatWs":
		if args := expressions(e); len(args) > 0 {
			args[0] = implicit(args[0], "text")
		}
	case "Nullif":
		e.Set("expression", implicit(r, n.typ(l)))
	case "Coalesce", "In", "Greatest", "Least":
		if (e.Class == "Greatest" || e.Class == "Least") && len(expressions(e)) == 1 {
			e.Set("this", implicit(l, n.typ(expressions(e)[0])))
		}
		for i, v := range expressions(e) {
			expressions(e)[i] = implicit(v, n.typ(l))
		}
	case "Case":
		n.normalizeCase(e)
	case "EQ", "NEQ", "NullSafeNEQ", "GT", "GTE", "LT", "LTE", "Like", "Add", "Sub", "Mul", "Div":
		if l.Class == "Cast" && castType(l) == "text" && n.typ(l.This()) == "varchar" && implicit(r, "text").Class == "Literal" {
			l = l.This()
			e.Set("this", l)
		}
		t := n.typ(l)
		if t == "varchar" {
			t = "text"
		}
		// Keep at least one type anchor: numeric division of two cast
		// integers must not become integer division.
		r = implicit(r, t)
		e.Set("expression", r)
		e.Set("this", implicit(l, n.typ(r)))
	case "JSONBExtract", "JSONBExtractScalar":
		e.Set("expression", implicit(r, "text[]"))
	case "JSONExtract", "JSONExtractScalar":
		e.Set("expression", implicit(r, "text"))
	}
	switch e.Class {
	case "EQ", "NEQ", "NullSafeNEQ", "GT", "GTE", "LT", "LTE", "Like", "In", "And", "Or", "Is", "Not", "Add", "Sub", "Mul", "Div", "JSONBExtract", "JSONBExtractScalar", "JSONExtract", "JSONExtractScalar":
		return sqlglot.New("Paren", sqlglot.Arg{Key: "this", Value: e})
	}
	return e
}

func inOrder(e *expr) bool {
	for p := e.Parent; p != nil && p.Class != "Select"; p = p.Parent {
		if p.Class == "Order" {
			return true
		}
	}
	return false
}

func (n normalizer) caseType(e *expr) string {
	branches, _ := e.Args["ifs"].([]*expr)
	def := child(e, "default")
	values := []*expr{def}
	for _, b := range branches {
		values = append(values, child(b, "true"))
	}
	var typ string
	for _, v := range values {
		if v == nil || v.Class == "Null" || v.Class == "Cast" && v.This().Class == "Null" {
			continue
		}
		t := n.typ(v)
		if v.Class == "Literal" && v.Args["is_string"] == true {
			t = "text"
		}
		if t == "" || typ != "" && t != typ {
			return ""
		}
		typ = t
	}
	return typ
}

func (n normalizer) normalizeCase(e *expr) {
	typ := n.caseType(e)
	if typ == "" {
		return
	}
	branches, _ := e.Args["ifs"].([]*expr)
	for _, b := range branches {
		b.Set("true", implicit(child(b, "true"), typ))
	}
	def := implicit(child(e, "default"), typ)
	if def != nil && def.Class == "Null" {
		def = nil
	}
	e.Set("default", def)
}
