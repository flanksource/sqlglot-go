package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

const (
	viewKind         = "view"
	materializedKind = "materialized-view"
)

// tableFeatures lists the tables that carry a feature the native snapshot
// cannot hold; the whole table is refused. A trigger is not one: PostgreSQL
// keeps it across every ALTER TABLE except a retype or drop of a column it
// reads, which requires a declared replacement.
const tableFeatures = `
SELECT c.relname, 'partitioned or foreign table' FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = $1 AND c.relkind IN ('p','f')
UNION ALL SELECT c.relname, 'partition' FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = $1 AND c.relispartition
UNION ALL SELECT c.relname, 'row level security' FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = $1 AND c.relkind = 'r' AND (c.relrowsecurity OR c.relforcerowsecurity)
UNION ALL SELECT c.relname, 'table inheritance' FROM pg_inherits i JOIN pg_class c ON c.oid IN (i.inhrelid, i.inhparent)
 JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1`

// Only validated foreign keys can relinquish their deferrability refusal.
const constraintFeatures = `
SELECT c.relname, k.conname, k.contype = 'f', k.condeferrable, k.condeferred, k.convalidated
 FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = $1 AND k.contype <> 't' AND (k.contype IN ('f','x') OR k.condeferrable OR NOT k.convalidated)`

func readTableProperties(ctx context.Context, q engine.Querier, schemaName string, extras *atlasdriver.Extras) (returnErr error) {
	rows, err := q.QueryContext(ctx, `SELECT c.relname, c.relpersistence = 'u', o.option_name,
 CASE WHEN o.option_name = 'autovacuum_enabled' THEN o.option_value::boolean::text ELSE o.option_value END
 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 LEFT JOIN LATERAL pg_options_to_table(c.reloptions) o
 ON o.option_name = 'fillfactor' OR starts_with(o.option_name, 'autovacuum_')
 WHERE n.nspname = $1 AND c.relkind = 'r'`, schemaName)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	extras.Tables = make(atlasdriver.TableProperties)
	for rows.Next() {
		var name string
		var unlogged bool
		var key, val sql.NullString
		if err := rows.Scan(&name, &unlogged, &key, &val); err != nil {
			return err
		}
		t := extras.Tables[name]
		t.Unlogged = &unlogged
		if key.Valid {
			if t.StorageParams == nil {
				t.StorageParams = make(map[string]string)
			}
			// reloptions retains the spelling supplied by scripts (e.g. 0.050).
			if n, err := strconv.ParseFloat(val.String, 64); err == nil {
				val.String = strconv.FormatFloat(n+0, 'f', -1, 64)
			}
			t.StorageParams[key.String] = val.String
		}
		extras.Tables[name] = t
	}
	return rows.Err()
}

func readConstraints(ctx context.Context, q engine.Querier, schemaName string, extras *atlasdriver.Extras) (returnErr error) {
	rows, err := q.QueryContext(ctx, constraintFeatures, schemaName)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	for rows.Next() {
		var table, name string
		var foreign, deferrable, deferred, valid bool
		if err := rows.Scan(&table, &name, &foreign, &deferrable, &deferred, &valid); err != nil {
			return err
		}
		if foreign {
			mode := "NOT_DEFERRABLE"
			if deferred {
				mode = "INITIALLY_DEFERRED"
			} else if deferrable {
				mode = "INITIALLY_IMMEDIATE"
			}
			t := extras.Tables[table]
			if t.Deferrable == nil {
				t.Deferrable = make(map[string]string)
			}
			t.Deferrable[name] = mode
			extras.Tables[table] = t
			if valid && !deferrable {
				continue
			}
		}
		extras.Refusals = append(extras.Refusals, engine.Refusal{
			Object: migrate.Name{Schema: schemaName, Name: table}, Member: name,
			DeferrableFK: foreign && valid && deferrable,
			Reason:       fmt.Sprintf("constraint %s is an exclusion, deferrable or not validated constraint", name),
		})
	}
	return rows.Err()
}

// otherObjects lists objects of the schema the dialect does not manage; the
// second column names the kind, which becomes the refusal's member so a
// refusal of a function never matches a table of the same name.
const otherObjects = `
SELECT c.relname, 'sequence' FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = $1 AND c.relkind = 'S'
   AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = c.oid AND d.deptype IN ('a','i'))
UNION ALL SELECT DISTINCT p.proname, 'function' FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
 WHERE n.nspname = $1 AND p.prokind <> 'f' AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid='pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
UNION ALL SELECT t.typname, 'domain' FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
 WHERE n.nspname = $1 AND t.typtype = 'd'
UNION ALL SELECT t.typname, 'extension enum' FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
 JOIN pg_depend d ON d.classid='pg_type'::regclass AND d.objid=t.oid AND d.deptype='e'
 WHERE n.nspname = $1 AND t.typtype = 'e'
UNION ALL SELECT t.typname, 'type' FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
 WHERE n.nspname = $1 AND ((t.typtype = 'c' AND EXISTS (SELECT 1 FROM pg_class c WHERE c.oid = t.typrelid AND c.relkind = 'c')) OR t.typtype = 'r')`

const viewDefinitions = `
SELECT c.relname, c.relkind::text, pg_get_viewdef(c.oid, true) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = $1 AND c.relkind IN ('v','m') ORDER BY c.relname`

// Extras reports what Atlas does not model: tables carrying features the
// snapshot cannot hold (refused whole), other schema objects (refused by
// name) and views, which are carried as definitions so a forced rebuild can
// drop and re-create them.
func (backend) Extras(ctx context.Context, q engine.Querier, schemaName string) (atlasdriver.Extras, error) {
	var extras atlasdriver.Extras
	tables, err := queryPairs(ctx, q, tableFeatures, schemaName)
	if err != nil {
		return extras, fmt.Errorf("inspect table features: %w", err)
	}
	for _, t := range tables {
		extras.Refusals = append(extras.Refusals, engine.Refusal{Object: migrate.Name{Schema: schemaName, Name: t[0]}, Reason: t[1]})
	}
	if err := readTableProperties(ctx, q, schemaName, &extras); err != nil {
		return extras, fmt.Errorf("inspect table properties: %w", err)
	}
	if err := readConstraints(ctx, q, schemaName, &extras); err != nil {
		return extras, fmt.Errorf("inspect constraint features: %w", err)
	}
	others, err := queryPairs(ctx, q, otherObjects, schemaName)
	if err != nil {
		return extras, fmt.Errorf("inspect other objects: %w", err)
	}
	for _, o := range others {
		if o[1] == "extension enum" {
			extras.ExternalEnums = append(extras.ExternalEnums, o[0])
			continue
		}
		extras.Refusals = append(extras.Refusals, engine.Refusal{
			Object: migrate.Name{Schema: schemaName, Name: o[0]}, Member: o[1], Reason: fmt.Sprintf("%s objects are not managed", o[1]),
		})
	}
	extras.Definitions, err = liveViews(ctx, q, schemaName)
	return extras, err
}

func liveViews(ctx context.Context, q engine.Querier, schemaName string) (_ []migrate.Definition, returnErr error) {
	rows, err := q.QueryContext(ctx, viewDefinitions, schemaName)
	if err != nil {
		return nil, fmt.Errorf("inspect views: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	var out []migrate.Definition
	for rows.Next() {
		var name, relkind, body string
		if err := rows.Scan(&name, &relkind, &body); err != nil {
			return nil, err
		}
		kind := viewKind
		if relkind == "m" {
			kind = materializedKind
		}
		out = append(out, migrate.Definition{Name: migrate.Name{Schema: schemaName, Name: name}, Kind: kind, SQL: body})
	}
	return out, rows.Err()
}

func queryPairs(ctx context.Context, q engine.Querier, query string, args ...any) (_ [][2]string, returnErr error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	var out [][2]string
	for rows.Next() {
		var a, b sql.NullString
		if err := rows.Scan(&a, &b); err != nil {
			return nil, err
		}
		out = append(out, [2]string{a.String, b.String})
	}
	return out, rows.Err()
}
