package postgres

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/sqlglot"
)

// AddDefinitions checks the whole folder before connecting. PostgreSQL
// resolves signatures (including aliases and OUT arguments) in the shadow.
func AddDefinitions(files map[string]string, schema string, desired *migrate.Schema) error {
	var attachments []migrate.Definition
	for _, file := range slices.Sorted(maps.Keys(files)) {
		data := files[file]
		if !utf8.ValidString(data) || strings.ContainsRune(data, 0) {
			return fmt.Errorf("%s: expected UTF-8 SQL without NUL", file)
		}
		tokens, err := sqlglot.Tokenize(data, Name)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		text := []rune(data)
		for number := 1; len(tokens) > 0; {
			end := statementEnd(tokens)
			stmt := tokens[:end]
			tokens = tokens[min(end+1, len(tokens)):]
			if len(stmt) == 0 {
				continue
			}
			source := fmt.Sprintf("%s statement %d", file, number)
			number++
			d, err := declaration(text, stmt, schema)
			if err != nil {
				return fmt.Errorf("%s: %w", source, err)
			}
			d.Source = source
			if d.CreateSQL == "" {
				if len(d.Permissions) > 0 {
					d.Permissions[0].Source, d.Permissions[0].File = source, file
				}
				attachments = append(attachments, d)
				continue
			}
			if d.View != nil || d.Trigger != nil {
				for _, old := range desired.Definitions {
					if d.Trigger != nil && sameTarget(old, d) {
						return fmt.Errorf("%s: duplicate trigger %s declared at %s", source, triggerTarget(d), old.Source)
					}
					if d.View != nil && old.View != nil && old.Name == d.Name {
						return fmt.Errorf("%s: duplicate view %s declared at %s", source, d.Name.Name, old.Source)
					}
				}
			}
			desired.Definitions = append(desired.Definitions, d)
		}
	}
	for _, c := range attachments {
		i := slices.IndexFunc(desired.Definitions, func(d migrate.Definition) bool { return d.CreateSQL != "" && sameTarget(d, c) })
		if i < 0 {
			if c.Trigger != nil {
				return fmt.Errorf("%s: trigger %s not declared in the definitions folder", c.Source, triggerTarget(c))
			}
			return fmt.Errorf("%s: %s %s not declared in the definitions folder", c.Source, c.Kind, c.Name.Name)
		}
		d := &desired.Definitions[i]
		if len(c.Permissions) > 0 {
			p := c.Permissions[0]
			for _, prior := range d.Permissions {
				if prior.Signature == p.Signature && prior.File != p.File {
					return fmt.Errorf("%s: permissions for function %s split across files; first declared at %s", p.Source, p.Signature, prior.Source)
				}
			}
			d.Permissions = append(d.Permissions, c.Permissions...)
			continue
		}
		d.Comments = append(d.Comments, migrate.SQLComment{SQL: c.SQL, Source: c.Source})
	}
	return nil
}

func sameTarget(a, b migrate.Definition) bool {
	return a.Kind == b.Kind && a.Name == b.Name && (b.Trigger == nil || a.Trigger != nil && a.Trigger.Name == b.Trigger.Name)
}

// Quoted bodies and nested comments are already opaque to the tokenizer.
// A CASE inside an SQL-standard body has its own END.
func statementEnd(tokens []sqlglot.Token) int {
	depth := 0
	for i, t := range tokens {
		switch t.Type {
		case sqlglot.TokBEGIN:
			if i+1 < len(tokens) && strings.EqualFold(tokens[i+1].Text, "atomic") {
				depth++
			}
		case sqlglot.TokCASE:
			if depth > 0 {
				depth++
			}
		case sqlglot.TokEND:
			if depth > 0 {
				depth--
			}
		case sqlglot.TokSEMICOLON:
			if depth == 0 {
				return i
			}
		}
	}
	return len(tokens)
}

func declaration(text []rune, tokens []sqlglot.Token, schema string) (migrate.Definition, error) {
	var d migrate.Definition
	word := func(i int) string {
		if i >= len(tokens) {
			return ""
		}
		t := tokens[i]
		return strings.ToLower(string(text[t.Start : t.End+1]))
	}
	sql := string(text[tokens[0].Start : tokens[len(tokens)-1].End+1])
	if word(0) == "grant" || word(0) == "revoke" {
		return permissionDeclaration(text, tokens, schema)
	}
	kind := 1
	comment := word(0) == "comment" && word(1) == "on"
	if comment {
		kind = 2
	} else if word(1) == "or" && word(2) == "replace" {
		kind = 3
	} else if word(1) == "constraint" && word(2) == "trigger" {
		kind = 2
	}
	d.Kind = word(kind)
	if (!comment && word(0) != "create") || (d.Kind != "function" && d.Kind != "view" && d.Kind != "trigger") {
		return d, fmt.Errorf("unsupported definition: %.100s", sql)
	}
	ident := func(i int) string {
		if tokens[i].Type == sqlglot.TokIDENTIFIER {
			return tokens[i].Text
		}
		return word(i)
	}
	if d.Kind == "trigger" && len(tokens) > kind+1 {
		d.Trigger = &migrate.Trigger{Name: ident(kind + 1)}
		kind += 2
		for kind < len(tokens) && word(kind) != "on" {
			kind++
		}
	}
	if len(tokens) <= kind+3 || word(kind+2) != "." || word(kind+4) == "." {
		return d, fmt.Errorf("expected a schema-qualified %s target: %.100s", d.Kind, sql)
	}
	d.Name = migrate.Name{Schema: ident(kind + 1), Name: ident(kind + 3)}
	if d.Name.Schema != schema {
		return d, fmt.Errorf("schema %q is outside managed schema %q", d.Name.Schema, schema)
	}
	if comment {
		d.SQL = sql
		return d, nil
	}
	d.CreateSQL = sql
	if d.Kind == "function" {
		d.Function = &migrate.Function{}
	} else if d.Kind == "view" {
		d.View = &migrate.View{}
	} else {
		d.Dependencies = []migrate.Name{d.Name}
	}
	return d, nil
}

// The empty shadow uses plain CREATE so PostgreSQL rejects duplicate
// signatures. Never replace text in a quoted function body.
func createVerb(sql string, shadow, replace bool) string {
	tokens, err := sqlglot.Tokenize(sql, Name)
	if err != nil || len(tokens) < 4 {
		return sql
	}
	if strings.EqualFold(tokens[1].Text, "or") {
		if shadow {
			return "CREATE " + string([]rune(sql)[tokens[3].Start:])
		}
	} else if replace {
		return sql[:6] + " OR REPLACE" + sql[6:]
	}
	return sql
}
