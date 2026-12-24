package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	"github.com/flanksource/sqlglot-go/sqlglot"
)

// withScratch always supplies a transaction. Prepare forces PostgreSQL to
// accept exactly one statement, even for SQL bodies containing semicolons.
func scratchDDL(ctx context.Context, q engine.Querier, ddl string) error {
	stmt, err := q.(*sql.Tx).PrepareContext(ctx, ddl)
	if err != nil {
		return err
	}
	_, err = stmt.ExecContext(ctx)
	return errors.Join(err, stmt.Close())
}

// Unqualified relations already see pg_temp first. Never redirect a function
// call just because it shares a name with a shadow relation.
func shadowSQL(body string, shadow map[migrate.Name]bool) (string, error) {
	tokens, err := sqlglot.Tokenize(body, "postgres")
	if err != nil {
		return "", err
	}
	identifier := func(t sqlglot.Token) string {
		if t.Type == sqlglot.TokIDENTIFIER {
			return t.Text
		}
		return strings.ToLower(t.Text)
	}
	text := []rune(body)
	var out strings.Builder
	start := 0
	for i, t := range tokens {
		if i+2 >= len(tokens) || tokens[i+1].Type != sqlglot.TokDOT || t.Type == sqlglot.TokSTRING {
			continue
		}
		if i+3 < len(tokens) && tokens[i+3].Type == sqlglot.TokL_PAREN {
			continue
		}
		if shadow[migrate.Name{Schema: identifier(t), Name: identifier(tokens[i+2])}] {
			out.WriteString(string(text[start:t.Start]))
			out.WriteString("pg_temp")
			start = t.End + 1
		}
	}
	return out.String() + string(text[start:]), nil
}

// Compile the catalog queries from the inside out against the replacement
// outputs. A column can still exist but cease to support an operator or cast.
// A name-only check of pg_depend would miss that failure.
func checkReaders(ctx context.Context, q engine.Querier, found foundReaders, shadow map[migrate.Name]bool) error {
	pending := map[migrate.Name]readerRef{}
	referenced := map[migrate.Name]bool{}
	for _, r := range found.refs {
		if !shadow[r.table()] && !strings.HasPrefix(r.schema, "pg_temp_") {
			pending[r.table()] = r
			for _, dep := range found.reads[r.table()] {
				referenced[dep] = true
			}
		}
	}
	visiting := map[migrate.Name]bool{}
	var check func(migrate.Name) error
	check = func(n migrate.Name) error {
		r, ok := pending[n]
		if !ok {
			return nil
		}
		if visiting[n] {
			return fmt.Errorf("cyclic live dependency at %s", atlasdriver.NameString(n))
		}
		visiting[n] = true
		for _, dep := range found.reads[n] {
			if err := check(dep); err != nil {
				return err
			}
		}
		if err := compileReader(ctx, q, r, shadow, referenced[n]); err != nil {
			return fmt.Errorf("cannot rebuild %s.%s: %w", r.schema, r.name, err)
		}
		delete(pending, n)
		return nil
	}
	for _, r := range found.refs {
		if err := check(r.table()); err != nil {
			return err
		}
	}
	return nil
}

func compileReader(ctx context.Context, q engine.Querier, r readerRef, shadow map[migrate.Name]bool, referenced bool) error {
	var body string
	if r.kind == "f" {
		// Only parsed SQL bodies and signatures have catalog dependencies.
		// Use a fresh temporary routine, never replace the real one.
		var header string
		if err := q.QueryRowContext(ctx, `SELECT pg_get_functiondef(oid),format('%I.%I(', $2::text,proname) FROM pg_proc WHERE oid=$1`, r.oid, r.schema).Scan(&body, &header); err != nil {
			return err
		}
		_, args, ok := strings.Cut(body, header)
		if !ok {
			return fmt.Errorf("cannot identify function signature")
		}
		body, err := shadowSQL(args, shadow)
		if err != nil {
			return err
		}
		return scratchDDL(ctx, q, fmt.Sprintf("CREATE FUNCTION pg_temp.sqlglot_reader_%d(", r.oid)+body)
	}
	if err := q.QueryRowContext(ctx, "SELECT pg_get_viewdef($1::oid,true)", r.oid).Scan(&body); err != nil {
		return err
	}
	body, err := shadowSQL(body, shadow)
	if err != nil {
		return err
	}
	// Only intermediate results need their original name for downstream SQL.
	// Independent readers in different schemas share one temporary namespace.
	if !referenced {
		return scratchDDL(ctx, q, fmt.Sprintf("CREATE TEMP VIEW pg_temp.sqlglot_reader_%d", r.oid)+bodyMarker+body)
	}
	if err = scratchDDL(ctx, q, "CREATE TEMP VIEW "+atlasdriver.QuoteIdent(r.name)+bodyMarker+body); err != nil {
		return err
	}
	shadow[r.table()] = true
	return nil
}
