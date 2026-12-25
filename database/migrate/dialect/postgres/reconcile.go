package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"strings"

	atlaspostgres "ariga.io/atlas/sql/postgres"
	"ariga.io/atlas/sql/schema"
	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

// CheckStorageVersion runs before bundle writes and during live planning.
func CheckStorageVersion(ctx context.Context, q engine.Querier, desired migrate.Schema) error {
	const key = "autovacuum_vacuum_max_threshold"
	for _, t := range desired.Tables {
		if _, ok := t.StorageParams[key]; !ok {
			continue
		}
		var major int
		if err := q.QueryRowContext(ctx, `SELECT pg_catalog.current_setting('server_version_num')::int / 10000`).Scan(&major); err != nil {
			return err
		}
		if major < 18 {
			return fmt.Errorf("table %q: %s requires PostgreSQL 18 or later", t.Name.Name, key)
		}
		break
	}
	return nil
}

func reconcile(ctx context.Context, q engine.Querier, cur, des *schema.Schema, desired *migrate.Schema, tables engine.Diff) (bool, error) {
	if desired.Ownership != nil {
		o := *desired.Ownership
		desired.Ownership = &o
	}
	if err := CheckStorageVersion(ctx, q, *desired); err != nil {
		return false, err
	}
	var comparisons []comparison
	for _, t := range desired.Tables {
		if old, ok := cur.Table(t.Name.Name); ok {
			next, _ := des.Table(t.Name.Name)
			comparisons = append(comparisons, tableComparisons(old, next)...)
		}
	}
	if tables == nil && len(comparisons) == 0 {
		_, err := bindRemovals(ctx, q, desired.Ownership)
		return false, err
	}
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
			for _, c := range comparisons {
				same, err := s.same(ctx, c.query, c.object, c.key)
				if err != nil {
					return fmt.Errorf("normalize %s: %w", c.object, err)
				}
				if same {
					c.useLive()
					changed = true
				}
			}
			// Unit checks narrow the declarations to changed objects. Keep the
			// full set that the original planning pass bound in the shadow.
			if o := desired.Ownership; o != nil && o.Declared == nil {
				keys, err := declaredKeys(ctx, tx, desired.Definitions)
				if err != nil {
					return err
				}
				o.Declared = keys
			}
			removedTriggers, err := bindRemovals(ctx, live, desired.Ownership)
			if err != nil {
				return err
			}
			if err := checkRemovedInputs(ctx, tx, desired.Ownership); err != nil || tables == nil {
				return err
			}
			if err := s.validateBodies(ctx, *desired); err != nil {
				return err
			}
			if err := s.bindComments(ctx, *desired); err != nil {
				return err
			}
			triggers, ids, err := readTriggers(ctx, live, *desired)
			if err != nil {
				return err
			}
			prior := slices.Clone(desired.Definitions)
			if err := bindFunctions(ctx, live, tx, *desired, append(ids, removedTriggers...)); err != nil {
				return err
			}
			if err := s.bindPermissions(ctx, *desired, prior); err != nil {
				return err
			}
			if err := s.bindReferences(ctx, *desired); err != nil {
				return err
			}
			if err := s.bindViews(ctx, *desired, tables); err != nil {
				return err
			}
			return s.bindTriggers(ctx, *desired, tables, triggers)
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
		ddl = append(ddl, shadowDDL{name: c.Comment, sql: c.Cmd})
	}
	for i := range desired.Definitions {
		d := &desired.Definitions[i]
		switch {
		case d.CreateSQL != "":
			name := d.Source + " " + d.Kind + " " + atlasdriver.NameString(d.Name)
			if d.Function != nil {
				var sources []string
				for _, other := range desired.Definitions {
					if other.Name == d.Name && other.Function != nil && other.Source != d.Source {
						sources = append(sources, other.Source)
					}
				}
				if len(sources) > 0 {
					name += " (also declared at " + strings.Join(sources, ", ") + ")"
				}
			}
			ddl = append(ddl, shadowDDL{name: name, sql: createVerb(d.CreateSQL, true, false), definition: d})
		case d.Function != nil:
			ddl = append(ddl, shadowDDL{name: "function " + functionSignature(*d), sql: functionSQL(*d), definition: d})
		case d.View != nil:
			ddl = append(ddl, shadowDDL{name: "view " + atlasdriver.NameString(d.Name), sql: viewSQL(*d, "CREATE VIEW "), definition: d})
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

type comparison struct {
	query, object string
	key           any
	useLive       func()
}

func tableComparisons(live, desired *schema.Table) []comparison {
	const column = `SELECT pg_get_expr(d.adbin,d.adrelid) FROM pg_attrdef d JOIN pg_attribute a ON a.attrelid=d.adrelid AND a.attnum=d.adnum WHERE d.adrelid=$1::regclass AND a.attname=$2`
	const check = `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid=$1::regclass AND conname=$2`
	prefix := atlasdriver.QuoteIdent(live.Schema.Name) + "."
	table := prefix + atlasdriver.QuoteIdent(live.Name)
	var pending []comparison
	for _, c := range desired.Columns {
		if old, ok := live.Column(c.Name); ok && old.Default != nil && c.Default != nil && !reflect.DeepEqual(old.Default, c.Default) {
			pending = append(pending, comparison{column, table, c.Name, func() { c.Default = old.Default }})
		}
	}
	for _, c := range desired.Checks() {
		for _, old := range live.Checks() {
			if c.Name == "" || old.Name != c.Name || old.Expr == c.Expr {
				continue
			}
			pending = append(pending, comparison{check, table, c.Name, func() { c.Expr = old.Expr }})
		}
	}
	for _, idx := range desired.Indexes {
		old, ok := live.Index(idx.Name)
		if !ok || idx.Name == "" || !expressionsDiffer(old, idx) {
			continue
		}
		parts := orderedParts(old)
		for i, p := range orderedParts(idx) {
			if p.X == nil || exprText(p.X) == exprText(parts[i].X) {
				continue
			}
			pending = append(pending, comparison{indexColumnDef, prefix + atlasdriver.QuoteIdent(idx.Name), i + 1, func() { p.X = parts[i].X }})
		}
	}
	return pending
}
