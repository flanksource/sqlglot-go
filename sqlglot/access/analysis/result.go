package analysis

import (
	"github.com/flanksource/sqlglot-go/sqlglot"
	"strconv"
	"strings"
)

type Projection struct {
	Table    string
	Column   string
	Function string
	Calls    []Projection
}

type Predicate struct {
	Column     string
	Operator   string
	Parameters int
	Literal    bool
	NonBlank   bool
}

type Result struct {
	Projections []Projection
	Table       string
	Predicates  []Predicate
	Limit       int
	Complex     bool
}

func (c converter) result(root *sqlglot.Expression) *Result {
	if root.Class != "Select" {
		return nil
	}
	r := &Result{}
	for _, expr := range children(root) {
		r.Projections = append(r.Projections, c.projection(expr))
	}
	for _, k := range []string{"joins", "group", "having", "order", "distinct", "offset", "with_", "qualify", "into", "laterals", "windows"} {
		if root.Args[k] != nil {
			r.Complex = true
		}
	}
	if from := child(root, "from_"); from != nil && from.This() != nil && from.This().Class == "Table" {
		r.Table = from.This().Name()
	}
	if limit := child(root, "limit"); limit != nil {
		n := child(limit, "expression")
		if n == nil || n.Class != "Literal" || limit.Args["limit_options"] != nil {
			r.Complex = true
		} else {
			v, err := strconv.Atoi(n.Name())
			if err != nil || v <= 0 {
				r.Complex = true
			} else {
				r.Limit = v
			}
		}
	}
	if where := child(root, "where"); where != nil {
		r.inspect(where.This())
	}
	return r
}

func (c converter) projection(e *sqlglot.Expression) Projection {
	if e == nil {
		return Projection{}
	}
	if e.Class == "Alias" {
		return c.projection(e.This())
	}
	if e.Class == "Column" {
		return Projection{Column: e.Name()}
	}
	prefix := ""
	if e.Class == "Dot" {
		parts, ok := qualifierParts(e.This())
		if !ok {
			return Projection{}
		}
		prefix = strings.Join(parts, ".") + "."
		e = child(e, "expression")
		if e == nil {
			return Projection{}
		}
	}
	name, ok := sqlglot.FunctionName(e, c.dialect)
	if !ok {
		return Projection{}
	}
	p := Projection{Function: prefix + name}
	args := children(e)
	if e.Class != "Anonymous" && e.This() != nil {
		args = append([]*sqlglot.Expression{e.This()}, args...)
	}
	for _, a := range args {
		if sub := c.projection(a); sub.Function != "" {
			p.Calls = append(p.Calls, sub)
		}
	}
	return p
}

func emptyString(e *sqlglot.Expression) bool {
	return e != nil && e.Class == "Literal" && e.Args["is_string"] == true && e.Name() == ""
}

func (r *Result) inspect(e *sqlglot.Expression) {
	if e == nil || e.This() == nil {
		r.Complex = true
		return
	}
	left, right := e.This(), child(e, "expression")
	if e.Class == "And" {
		r.inspect(left)
		r.inspect(right)
		return
	}
	if e.Class == "Paren" {
		r.inspect(left)
		return
	}
	if e.Class == "NEQ" && left.Class == "Coalesce" && emptyString(right) && left.This() != nil && left.This().Class == "Column" && len(children(left)) == 1 && emptyString(children(left)[0]) {
		r.Predicates = append(r.Predicates, Predicate{Column: left.This().Name(), Operator: e.Class, NonBlank: true})
		return
	}
	if left.Class != "Column" || (e.Class != "EQ" && e.Class != "In") {
		r.Complex = true
		return
	}
	p := Predicate{Column: left.Name(), Operator: e.Class}
	values := []*sqlglot.Expression{right}
	if e.Class == "In" {
		values = children(e)
	}
	if len(values) == 0 {
		r.Complex = true
		return
	}
	for _, v := range values {
		if v == nil {
			r.Complex = true
			return
		}
		switch v.Class {
		case "Parameter", "Placeholder":
			p.Parameters++
		case "Literal":
			p.Literal = true
		default:
			r.Complex = true
			return
		}
	}
	r.Predicates = append(r.Predicates, p)
}
