package postgres

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	"github.com/lib/pq"
)

const OwnershipTable = "schema_migration_definitions"

func ownershipTable(schema string) string {
	return atlasdriver.QuoteIdent(schema) + "." + OwnershipTable
}

// Read every claim in one snapshot. The digest also covers other bundles:
// acquiring or releasing a second claim can invalidate a reviewed drop.
func readOwnership(ctx context.Context, q engine.Querier, schema, scope string) (*migrate.DefinitionOwnership, error) {
	o := &migrate.DefinitionOwnership{Schema: schema, Scope: scope}
	table := ownershipTable(schema)
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT pg_catalog.to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil || !exists {
		return o, err
	}
	rows, err := q.QueryContext(ctx, `SELECT kind,name,member,array_agg(scope ORDER BY scope COLLATE "C") FROM `+table+`
 GROUP BY kind,name,member ORDER BY kind COLLATE "C",name COLLATE "C",member COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	digest := sha256.New()
	enc := json.NewEncoder(digest)
	for rows.Next() {
		var key migrate.DefinitionKey
		var owners pq.StringArray
		if err := rows.Scan(&key.Kind, &key.Name, &key.Member, &owners); err != nil {
			return nil, err
		}
		if err := enc.Encode([]any{key, owners}); err != nil {
			return nil, err
		}
		if slices.Contains(owners, scope) {
			o.Previous = append(o.Previous, key)
			if len(owners) > 1 {
				o.Shared = append(o.Shared, key)
			}
		}
	}
	o.Baseline = hex.EncodeToString(digest.Sum(nil))
	return o, rows.Err()
}

// BundleOwnership never creates metadata. The empty-folder check also runs
// before pre-scripts. Moving every declaration into HCL is safe.
func BundleOwnership(ctx context.Context, q engine.Querier, schema, scope string, desired migrate.Schema, guardEmpty, complete bool) (*migrate.DefinitionOwnership, error) {
	o, err := readOwnership(ctx, q, schema, scope)
	if err != nil {
		return nil, fmt.Errorf("read definition ownership: %w", err)
	}
	declaresObjects := slices.ContainsFunc(desired.Definitions, func(d migrate.Definition) bool {
		return d.Function != nil || d.View != nil || d.Trigger != nil
	})
	// Dropping a table also releases its triggers from other bundles.
	mayDropTables := complete && o.Baseline != ""
	if len(o.Previous) == 0 && !mayDropTables && !declaresObjects {
		return nil, nil
	}
	if !guardEmpty {
		return o, nil
	}
	for _, key := range o.Previous {
		found := false
		for _, d := range desired.Definitions {
			if d.Name.Name != key.Name || d.Kind != key.Kind {
				continue
			}
			if d.View != nil {
				found = true
			} else if d.Function != nil {
				err := q.QueryRowContext(ctx, `SELECT coalesce(to_regprocedure($1)=to_regprocedure($2),false)`, functionSignature(d), atlasdriver.NameString(d.Name)+key.Member).Scan(&found)
				if err != nil {
					return nil, err
				}
			}
			if found {
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("missing or empty definitions directory: scope %q owns %d definitions; use WithAllowEmptyDefinitions() or --allow-empty-definitions to allow removal", scope, len(o.Previous))
		}
	}
	return o, nil
}

// Resolve aliases, argument modes and type modifiers in the same shadow
// that bound the SQL and HCL. Never store database-local type OIDs.
func declaredKeys(ctx context.Context, shadow engine.Querier, definitions []migrate.Definition) ([]migrate.DefinitionKey, error) {
	var keys []migrate.DefinitionKey
	for _, d := range definitions {
		key := migrate.DefinitionKey{Kind: d.Kind, Name: d.Name.Name}
		switch {
		case d.Trigger != nil:
			key.Member = d.Trigger.Name
		case d.Function != nil:
			var oid int64
			if err := shadow.QueryRowContext(ctx, `SELECT $1::regprocedure::oid`, functionSignature(d)).Scan(&oid); err != nil {
				return nil, err
			}
			if err := withEmptySearchPath(ctx, shadow, func(q engine.Querier) error {
				return q.QueryRowContext(ctx, `SELECT '('||oidvectortypes(proargtypes)||')' FROM pg_proc WHERE oid=$1`, oid).Scan(&key.Member)
			}); err != nil {
				return nil, err
			}
		case d.View == nil:
			continue
		}
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b migrate.DefinitionKey) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Member, b.Member))
	})
	return keys, nil
}

// The session already holds the migration advisory lock. These writes roll
// back with the DDL, including on a failed postcondition.
func recordOwnership(ctx context.Context, q engine.Querier, o *migrate.DefinitionOwnership) error {
	live, err := readOwnership(ctx, q, o.Schema, o.Scope)
	if err != nil {
		return err
	}
	if live.Baseline != o.Baseline {
		return fmt.Errorf("definition ownership changed since preview for schema %q; plan again", o.Schema)
	}
	if !o.Changed() {
		return nil
	}
	table := ownershipTable(o.Schema)
	if live.Baseline == "" {
		if _, err := q.ExecContext(ctx, `CREATE TABLE `+table+` (
 scope text NOT NULL, kind text NOT NULL, name text NOT NULL, member text NOT NULL,
 PRIMARY KEY (scope,kind,name,member))`); err != nil {
			return err
		}
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM `+table+` WHERE scope=$1 OR (kind='trigger' AND name=ANY($2))`, o.Scope, pq.Array(o.DroppedTables)); err != nil {
		return err
	}
	for _, key := range o.Declared {
		if _, err := q.ExecContext(ctx, `INSERT INTO `+table+` (scope,kind,name,member) VALUES ($1,$2,$3,$4)`, o.Scope, key.Kind, key.Name, key.Member); err != nil {
			return err
		}
	}
	return nil
}
