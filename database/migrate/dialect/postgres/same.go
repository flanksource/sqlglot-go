package postgres

import (
	"fmt"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	"github.com/flanksource/sqlglot-go/sqlglot"
)

// bodyMarker ends a view definition's header (CREATE VIEW name (columns)) and
// starts its stored query.
const bodyMarker = " AS\n"

// SameDependent decides whether a rebuilt dependent is back as it was. A view
// is compared on everything but the stored query text: kind, name, column
// list, owner, options, indexes, comments, column defaults, triggers, grants and
// the names of its rules. PostgreSQL prints a
// view's query from its parse tree, so a retype that makes a cast redundant
// (a varchar column read as text) changes the text of the very same view; the
// text that was re-created is the one the plan recorded, so comparing it again
// can only report that normalisation. Establishing "differs only by a
// redundant cast" safely is not cheap, so the body is ignored rather than
// guessed at. A rule's body is a query too, and is ignored for the same reason.
// Every other kind uses the strict engine comparison.
func (backend) SameDependent(before, after engine.Dependent) (bool, error) {
	if before.Kind != engine.DependentView || after.Kind != engine.DependentView {
		return engine.SameDefinition(before, after)
	}
	left, err := viewShape(before)
	if err != nil {
		return false, err
	}
	right, err := viewShape(after)
	if err != nil {
		return false, err
	}
	return left == right, nil
}

// viewShape is the definition without its query text and its rules' bodies.
func viewShape(d engine.Dependent) (string, error) {
	header, rest, ok := strings.Cut(d.Definition, bodyMarker)
	if !ok {
		return "", fmt.Errorf("postgres: view %s has an unrecognised definition: no %q", d.Table.Name, strings.TrimSpace(bodyMarker))
	}
	keyword := "VIEW"
	if strings.HasPrefix(header, "CREATE MATERIALIZED VIEW") {
		keyword = "MATERIALIZED VIEW"
	}
	owner := fmt.Sprintf(";\nALTER %s %s OWNER TO ", keyword, atlasdriver.NameString(d.Table))
	_, tail, ok := strings.Cut(rest, owner)
	if !ok {
		return "", fmt.Errorf("postgres: view %s has an unrecognised definition: no owner statement", d.Table.Name)
	}
	tail, err := withoutRuleBodies(tail)
	if err != nil {
		return "", fmt.Errorf("postgres: view %s: %w", d.Table.Name, err)
	}
	return header + "\x00" + tail, nil
}

// withoutRuleBodies cuts each CREATE RULE statement down to the rule's name. A
// rule may hold several statements in parentheses, and any string may hold a
// semicolon, so statements end only at a semicolon token outside parentheses.
func withoutRuleBodies(sql string) (string, error) {
	tokens, err := sqlglot.Tokenize(sql, "postgres")
	if err != nil {
		return "", fmt.Errorf("split its definition: %w", err)
	}
	text := []rune(sql) // Token positions count runes.
	var statements []string
	start, depth := 0, 0
	add := func(end int) {
		statement := strings.TrimSpace(string(text[start:end]))
		if strings.HasPrefix(statement, "CREATE RULE ") {
			statement, _, _ = strings.Cut(statement, bodyMarker)
		}
		statements = append(statements, statement)
	}
	for _, token := range tokens {
		switch token.Type {
		case sqlglot.TokL_PAREN:
			depth++
		case sqlglot.TokR_PAREN:
			depth--
		case sqlglot.TokSEMICOLON:
			if depth == 0 {
				add(token.Start)
				start = token.End + 1
			}
		}
	}
	add(len(text))
	return strings.Join(statements, ";\n"), nil
}
