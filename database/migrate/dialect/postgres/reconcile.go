package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	atlaspostgres "ariga.io/atlas/sql/postgres"
	"ariga.io/atlas/sql/schema"
	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

func reconcile(ctx context.Context, q engine.Querier, cur, des *schema.Schema, desired *migrate.Schema, tables engine.Diff) (bool, error) {
	ddl, err := desiredDDL(ctx, cur, des, *desired)
	if err != nil || len(ddl) == 0 {
		return false, err
	}
	var changed bool
	err = withCatalogRead(ctx, q, func(live engine.Querier) error {
		return withShadow(ctx, live, func(tx *sql.Tx) error {
			s := shadowSchema{tx: tx, live: live, installed: map[string]bool{}}
			if _, err := tx.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS "+atlasdriver.QuoteIdent(des.Name)); err != nil {
				return fmt.Errorf("create shadow schema: %w", err)
			}
			if err := s.discover(ctx, *desired, ddl); err != nil {
				return fmt.Errorf("resolve shadow dependencies: %w", err)
			}
			if err := withEmptySearchPath(ctx, live, func(q engine.Querier) error { return s.copyDependencies(ctx, q, ddl) }); err != nil {
				return err
			}
			for _, t := range desired.Tables {
				old, ok := cur.Table(t.Name.Name)
				if !ok {
					continue
				}
				next, _ := des.Table(t.Name.Name)
				rewritten, err := s.compareTable(ctx, old, next)
				if err != nil {
					return fmt.Errorf("normalize %s: %w", atlasdriver.NameString(t.Name), err)
				}
				changed = changed || rewritten
			}
			if tables == nil {
				return nil
			}
			if err := bindFunctions(ctx, live, tx, *desired); err != nil {
				return err
			}
			return s.bindViews(ctx, *desired, tables)
		})
	})
	return changed, err
}

// Let Atlas emit the same column types, defaults, checks and indexes as apply.
// Foreign keys do not affect binding, and can reference out-of-scope tables.
func desiredDDL(ctx context.Context, cur, des *schema.Schema, desired migrate.Schema) ([]shadowDDL, error) {
	var changes []schema.Change
	for _, o := range des.Objects {
		if e, ok := o.(*schema.EnumType); ok && slices.ContainsFunc(desired.Definitions, func(d migrate.Definition) bool { return d.Kind == "enum" && d.Name.Name == e.T }) {
			changes = append(changes, &schema.AddObject{O: e})
		}
	}
	for _, t := range desired.Tables {
		dt, _ := des.Table(t.Name.Name)
		table := *dt
		table.ForeignKeys = nil
		// ALTER TABLE retains the physical position of surviving columns. SELECT *
		// must see those columns in that order, including omitted partial members.
		if old, ok := cur.Table(dt.Name); ok {
			table.Columns = nil
			for _, c := range old.Columns {
				if next, ok := dt.Column(c.Name); ok {
					table.Columns = append(table.Columns, next)
				} else if t.Partial {
					col := *c
					col.Default = nil
					table.Columns = append(table.Columns, &col)
				}
			}
			for _, c := range dt.Columns {
				if _, ok := old.Column(c.Name); !ok {
					table.Columns = append(table.Columns, c)
				}
			}
		}
		changes = append(changes, &schema.AddTable{T: &table})
	}
	plan, err := atlaspostgres.DefaultPlan.PlanChanges(ctx, "shadow", changes)
	if err != nil {
		return nil, err
	}
	var ddl []shadowDDL
	for _, c := range plan.Changes {
		ddl = append(ddl, shadowDDL{c.Comment, c.Cmd})
	}
	for _, d := range desired.Definitions {
		switch {
		case d.Function != nil:
			ddl = append(ddl, shadowDDL{"function " + functionSignature(d), functionSQL(d)})
		case d.View != nil:
			ddl = append(ddl, shadowDDL{"view " + atlasdriver.NameString(d.Name), viewSQL(d, "CREATE VIEW ")})
		}
	}
	return ddl, nil
}

// Compare deparsed expressions, never their values: even a SELECT of a
// column default can advance a sequence or call a user function.
func (s *shadowSchema) same(ctx context.Context, query string, args ...any) (bool, error) {
	var old, want string
	if err := s.live.QueryRowContext(ctx, query, args...).Scan(&old); err != nil {
		return false, err
	}
	if err := s.tx.QueryRowContext(ctx, query, args...).Scan(&want); err != nil {
		return false, err
	}
	return old == want, nil
}

func (s *shadowSchema) compareTable(ctx context.Context, live, desired *schema.Table) (bool, error) {
	const column = `SELECT pg_get_expr(d.adbin,d.adrelid) FROM pg_attrdef d JOIN pg_attribute a ON a.attrelid=d.adrelid AND a.attnum=d.adnum WHERE d.adrelid=$1::regclass AND a.attname=$2`
	const check = `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid=$1::regclass AND conname=$2`
	prefix := atlasdriver.QuoteIdent(live.Schema.Name) + "."
	table := prefix + atlasdriver.QuoteIdent(live.Name)
	changed := false
	for _, c := range desired.Columns {
		if old, ok := live.Column(c.Name); ok && old.Default != nil && c.Default != nil {
			same, err := s.same(ctx, column, table, c.Name)
			if err != nil {
				return false, err
			}
			if same {
				c.Default, changed = old.Default, true
			}
		}
	}
	for _, c := range desired.Checks() {
		for _, old := range live.Checks() {
			if c.Name == "" || old.Name != c.Name || old.Expr == c.Expr {
				continue
			}
			same, err := s.same(ctx, check, table, c.Name)
			if err != nil {
				return false, err
			}
			if same {
				c.Expr, changed = old.Expr, true
			}
		}
	}
	for _, idx := range desired.Indexes {
		old, ok := live.Index(idx.Name)
		if !ok || idx.Name == "" || !expressionsDiffer(old, idx) {
			continue
		}
		for i, p := range orderedParts(idx) {
			if p.X == nil {
				continue
			}
			same, err := s.same(ctx, indexColumnDef, prefix+atlasdriver.QuoteIdent(idx.Name), i+1)
			if err != nil {
				return false, err
			}
			if same {
				p.X, changed = orderedParts(old)[i].X, true
			}
		}
	}
	return changed, nil
}
