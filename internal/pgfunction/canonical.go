// Package pgfunction compares PostgreSQL 17 CREATE FUNCTION declarations.
package pgfunction

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
)

// PostgreSQL stores string bodies verbatim in pg_proc.prosrc. Parsing them as
// SELECTs would lose comments, whitespace inside strings and procedural code.
type definition struct {
	Schema, Name   string
	Arguments      []argument
	Result         string
	Table          []argument
	Language, Body string
	Options        map[string]string
	SearchPath     []string
}

type argument struct {
	Mode, Name, Type, Default, DefaultCast string
}

// Canonical returns a comparison key, not executable SQL. defaultSchema is the
// creation schema and the only user schema assumed visible for type lookup.
// The SQLGlot CREATE FUNCTION grammar does not cover PostgreSQL's SET and
// security clauses. Use its lexer and reject unsupported clauses explicitly.
func Canonical(ddl, defaultSchema string) (string, error) {
	tokens, err := sqlglot.Tokenize(ddl, "postgres")
	if err != nil {
		return "", err
	}
	p := parser{schema: defaultSchema}
	for _, t := range tokens {
		switch t.Type {
		case sqlglot.TokSTRING, sqlglot.TokHEREDOC_STRING:
			p.words = append(p.words, "'"+t.Text)
		case sqlglot.TokIDENTIFIER:
			p.words = append(p.words, strconv.Quote(t.Text))
		case sqlglot.TokSQL_SECURITY:
			// LANGUAGE sql ends before the SECURITY DEFINER clause.
			p.words = append(p.words, "sql", "security")
		default:
			p.words = append(p.words, strings.ToLower(t.Text))
		}
	}
	if !p.take("create") {
		return "", fmt.Errorf("expected CREATE FUNCTION")
	}
	p.take("or", "replace")
	if !p.take("function") {
		return "", fmt.Errorf("expected FUNCTION")
	}
	d := definition{Schema: defaultSchema, Name: p.ident(), Options: map[string]string{}}
	if p.take(".") {
		d.Schema, d.Name = d.Name, p.ident()
	}
	d.Arguments, err = p.arguments()
	if err != nil {
		return "", err
	}
	if !p.take("returns") {
		return "", fmt.Errorf("expected RETURNS")
	}
	if p.take("table") {
		d.Table, err = p.arguments()
		if err != nil {
			return "", err
		}
	} else {
		set := p.take("setof")
		d.Result = p.dataType()
		if d.Result == "" {
			return "", fmt.Errorf("missing return type")
		}
		if set {
			d.Result = "setof " + d.Result
		}
	}
	hasBody := false
	for len(p.words) > 0 && !p.take(";") {
		switch {
		case p.take("as"):
			if hasBody || !strings.HasPrefix(p.peek(), "'") {
				return "", fmt.Errorf("expected one quoted function body")
			}
			d.Body = p.pop()[1:]
			hasBody = true
		case p.take("language"):
			d.Language = strings.TrimPrefix(p.ident(), "'")
		case p.take("volatile"), p.take("called", "on", "null", "input"), p.take("security", "invoker"), p.take("parallel", "unsafe"), p.take("not", "leakproof"):
			// pg_get_functiondef omits these defaults.
		case p.take("strict"), p.take("returns", "null", "on", "null", "input"):
			d.Options["strict"] = "true"
		case p.take("stable"):
			d.Options["volatility"] = "stable"
		case p.take("immutable"):
			d.Options["volatility"] = "immutable"
		case p.take("security", "definer"):
			d.Options["security"] = "definer"
		case p.take("parallel"):
			if p.peek() != "safe" && p.peek() != "restricted" {
				return "", fmt.Errorf("invalid PARALLEL mode")
			}
			d.Options["parallel"] = p.pop()
		case p.take("leakproof"):
			d.Options["leakproof"] = "true"
		case p.peek() == "cost" || p.peek() == "rows":
			key := p.pop()
			v, err := strconv.ParseFloat(p.pop(), 32)
			if err != nil || v <= 0 {
				return "", fmt.Errorf("invalid %s", key)
			}
			if !(key == "cost" && v == 100 || key == "rows" && v == 1000) {
				d.Options[key] = strconv.FormatFloat(v, 'g', -1, 32)
			}
		case p.take("set", "search_path"):
			if !p.take("=") && !p.take("to") {
				return "", fmt.Errorf("expected SET search_path TO")
			}
			for {
				d.SearchPath = append(d.SearchPath, strings.TrimPrefix(p.ident(), "'"))
				if !p.take(",") {
					break
				}
			}
		default:
			return "", fmt.Errorf("unsupported function clause %q", p.peek())
		}
	}
	if len(p.words) != 0 || !hasBody || d.Name == "" || (d.Language != "sql" && d.Language != "plpgsql") {
		return "", fmt.Errorf("expected one quoted SQL or PL/pgSQL function")
	}
	b, err := json.Marshal(d)
	return string(b), err
}

type parser struct {
	schema string
	words  []string
}

func (p *parser) peek() string {
	if len(p.words) == 0 {
		return ""
	}
	return p.words[0]
}

func (p *parser) pop() string {
	if len(p.words) == 0 {
		return ""
	}
	w := p.words[0]
	p.words = p.words[1:]
	return w
}

func (p *parser) ident() string {
	w := p.pop()
	if strings.HasPrefix(w, `"`) {
		s, _ := strconv.Unquote(w)
		return s
	}
	return w
}

func (p *parser) take(words ...string) bool {
	if len(p.words) < len(words) {
		return false
	}
	for i, w := range words {
		if p.words[i] != w {
			return false
		}
	}
	p.words = p.words[len(words):]
	return true
}

func (p *parser) dataType() string {
	word := p.pop()
	switch word {
	case "int", "int4":
		word = "integer"
	case "int8":
		word = "bigint"
	case "int2":
		word = "smallint"
	case "bool":
		word = "boolean"
	case "character":
		if p.take("varying") {
			word = "varchar"
		}
	case "timestamp":
		if p.take("with", "time", "zone") {
			word = "timestamptz"
		} else {
			p.take("without", "time", "zone")
		}
	default:
		if p.take(".") {
			if word == p.schema {
				word = p.pop()
			} else {
				word += "." + p.pop()
			}
		}
	}
	if p.take("[", "]") {
		word += "[]"
	}
	return word
}

func (p *parser) arguments() ([]argument, error) {
	if !p.take("(") {
		return nil, fmt.Errorf("expected parameter list")
	}
	if p.take(")") {
		return nil, nil
	}
	var args []argument
	for {
		var a argument
		switch p.peek() {
		case "in":
			p.pop()
		case "out", "inout", "variadic":
			a.Mode = p.pop()
		}
		// A type alone is an unnamed argument. Retry with a leading name
		// only if the first type did not consume the whole declaration.
		start := p.words
		a.Type = p.dataType()
		switch p.peek() {
		case ",", ")", "default", "=":
		default:
			p.words = start
			a.Name = p.ident()
			a.Type = p.dataType()
		}
		if a.Type == "" {
			return nil, fmt.Errorf("missing parameter type")
		}
		if p.take("default") || p.take("=") {
			a.Default = p.pop()
			if a.Default == "" {
				return nil, fmt.Errorf("missing parameter default")
			}
			if p.take("::") {
				typ := p.dataType()
				if typ != a.Type || (a.Default != "null" && !strings.HasPrefix(a.Default, "'")) {
					a.DefaultCast = typ
				}
			}
		}
		args = append(args, a)
		if p.take(")") {
			return args, nil
		}
		if !p.take(",") {
			return nil, fmt.Errorf("unsupported parameter syntax near %q", p.peek())
		}
	}
}
