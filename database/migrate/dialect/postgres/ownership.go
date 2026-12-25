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

// Keep this scope's claims explicitly and hash all other scopes. Replaying
// our own plan must not mask another bundle acquiring or releasing a claim.
func readOwnership(ctx context.Context, q engine.Querier, schema, scope string) (*migrate.DefinitionOwnership, error) {
	o := &migrate.DefinitionOwnership{Schema: schema, Scope: scope}
	table := ownershipTable(schema)
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT pg_catalog.to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil || !exists {
		return o, err
	}
	rows, err := q.QueryContext(ctx, `SELECT kind,name,member,scope,from_sql,
 count(*) OVER (PARTITION BY kind,name,member) > 1 FROM `+table+`
 ORDER BY kind COLLATE "C",name COLLATE "C",member COLLATE "C",scope COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	digest := sha256.New()
	enc := json.NewEncoder(digest)
	var otherScopes bool
	for rows.Next() {
		var key migrate.DefinitionKey
		var owner string
		var fromSQL, shared bool
		if err := rows.Scan(&key.Kind, &key.Name, &key.Member, &owner, &fromSQL, &shared); err != nil {
			return nil, err
		}
		if owner != scope {
			otherScopes = true
			if key.Kind == "trigger" {
				o.OtherTriggers = append(o.OtherTriggers, migrate.TriggerOwner{Table: key.Name, Trigger: key.Member, Scope: owner})
			}
			if err := enc.Encode([]any{key, owner, fromSQL}); err != nil {
				return nil, err
			}
			continue
		}
		o.Previous = append(o.Previous, key)
		if fromSQL {
			o.PreviousSQL = append(o.PreviousSQL, key)
		}
		if shared {
			o.Shared = append(o.Shared, key)
		}
	}
	if otherScopes {
		o.Baseline = hex.EncodeToString(digest.Sum(nil))
	}
	return o, rows.Err()
}

// BundleOwnership never creates metadata. The empty-folder check also runs
// before pre-scripts. Moving every declaration into HCL is safe.
func BundleOwnership(ctx context.Context, q engine.Querier, schema, scope string, desired migrate.Schema, guardEmpty, allowDrops, complete bool) (*migrate.DefinitionOwnership, error) {
	o, err := readOwnership(ctx, q, schema, scope)
	if err != nil {
		return nil, fmt.Errorf("read definition ownership: %w", err)
	}
	if len(o.Previous) == 0 && !allowDrops && len(desired.Tables) == 0 && len(desired.Definitions) == 0 {
		return nil, nil
	}
	o.AllowDrops, o.CompleteSchema = allowDrops, complete
	if !guardEmpty {
		return o, nil
	}
	for _, key := range o.PreviousSQL {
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
			return nil, fmt.Errorf("missing or empty definitions directory: scope %q owns %d SQL definitions; use WithAllowEmptyDefinitions() or --allow-empty-definitions to allow removal", scope, len(o.PreviousSQL))
		}
	}
	return o, nil
}

// Resolve aliases, argument modes and type modifiers in the same shadow
// that bound the SQL and HCL. Never store database-local type OIDs.
func bindDeclarations(ctx context.Context, shadow engine.Querier, desired migrate.Schema) error {
	o := desired.Ownership
	// Unit checks narrow the declarations. Keep the full set from planning.
	if o == nil || o.Declared != nil {
		return nil
	}
	for _, t := range desired.Tables {
		o.Declared = append(o.Declared, migrate.DefinitionKey{Kind: "table", Name: t.Name.Name})
	}
	for _, d := range desired.Definitions {
		key := migrate.DefinitionKey{Kind: d.Kind, Name: d.Name.Name}
		switch {
		case d.Trigger != nil:
			key.Member = d.Trigger.Name
		case d.Function != nil:
			var oid int64
			if err := shadow.QueryRowContext(ctx, `SELECT $1::regprocedure::oid`, functionSignature(d)).Scan(&oid); err != nil {
				return err
			}
			if err := withEmptySearchPath(ctx, shadow, func(q engine.Querier) error {
				return q.QueryRowContext(ctx, `SELECT '('||oidvectortypes(proargtypes)||')' FROM pg_proc WHERE oid=$1`, oid).Scan(&key.Member)
			}); err != nil {
				return err
			}
		case d.View == nil && d.Kind != "enum":
			continue
		}
		o.Declared = append(o.Declared, key)
		if d.CreateSQL != "" {
			o.DeclaredSQL = append(o.DeclaredSQL, key)
		}
	}
	if !o.AllowDrops {
		for _, key := range o.Previous {
			if (key.Kind == "table" || key.Kind == "enum") && !slices.Contains(o.Declared, key) {
				o.Declared = append(o.Declared, key)
			}
		}
	}
	compare := func(a, b migrate.DefinitionKey) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Member, b.Member))
	}
	slices.SortFunc(o.Declared, compare)
	slices.SortFunc(o.DeclaredSQL, compare)
	return nil
}

// The session already holds the migration advisory lock. These writes roll
// back with the DDL. If this scope already reached its target, the engine
// must verify that the DDL also ran before accepting a replay.
func recordOwnership(ctx context.Context, q engine.Querier, o *migrate.DefinitionOwnership) (replay bool, err error) {
	live, err := readOwnership(ctx, q, o.Schema, o.Scope)
	if err != nil {
		return false, err
	}
	if live.Baseline != o.Baseline || !slices.Equal(live.Previous, o.Previous) || !slices.Equal(live.PreviousSQL, o.PreviousSQL) {
		if live.Baseline == o.Baseline && slices.Equal(live.Previous, o.Declared) && slices.Equal(live.PreviousSQL, o.DeclaredSQL) {
			return true, nil
		}
		return false, fmt.Errorf("definition ownership changed since preview for schema %q; plan again", o.Schema)
	}
	if !o.Changed() {
		return false, nil
	}
	table := ownershipTable(o.Schema)
	if live.Baseline == "" && len(live.Previous) == 0 {
		if _, err := q.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+table+` (
 scope text NOT NULL, kind text NOT NULL, name text NOT NULL, member text NOT NULL, from_sql boolean NOT NULL,
 PRIMARY KEY (scope,kind,name,member))`); err != nil {
			return false, err
		}
	}
	// Complete-schema drops can remove other bundles' tables and enums. Do
	// not let their old claims attach to a future object of the same name.
	if _, err := q.ExecContext(ctx, `DELETE FROM `+table+` WHERE scope=$1
 OR (kind IN ('table','trigger') AND name=ANY($2)) OR (kind='enum' AND name=ANY($3))`, o.Scope, pq.Array(o.DroppedTables), pq.Array(o.DroppedEnums)); err != nil {
		return false, err
	}
	for _, key := range o.Declared {
		if _, err := q.ExecContext(ctx, `INSERT INTO `+table+` (scope,kind,name,member,from_sql) VALUES ($1,$2,$3,$4,$5)`, o.Scope, key.Kind, key.Name, key.Member, slices.Contains(o.DeclaredSQL, key)); err != nil {
			return false, err
		}
	}
	return false, nil
}
