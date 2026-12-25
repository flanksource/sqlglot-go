package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

// Match only the recorded kind and exact identity. In particular a table or
// materialized view that replaced an ordinary view is not ours to remove.
const liveRemoval = `WITH target(cls,id,ddl) AS (
 SELECT 'pg_proc'::regclass,p.oid,pg_get_functiondef(p.oid)
 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
 WHERE $1='function' AND n.nspname=$2 AND p.proname=$3 AND p.prokind='f' AND '('||oidvectortypes(p.proargtypes)||')'=$4
 UNION ALL
 SELECT 'pg_class'::regclass,c.oid,format('CREATE VIEW %I.%I AS %s',n.nspname,c.relname,pg_get_viewdef(c.oid,false))
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE $1='view' AND n.nspname=$2 AND c.relname=$3 AND c.relkind='v'
 UNION ALL
 SELECT 'pg_trigger'::regclass,t.oid,pg_get_triggerdef(t.oid)
 FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE $1='trigger' AND n.nspname=$2 AND c.relname=$3 AND t.tgname=$4 AND NOT t.tgisinternal
)
SELECT cls::oid,id,ddl FROM target WHERE NOT EXISTS (
 SELECT FROM pg_depend WHERE classid=cls AND objid=id AND deptype='e')`

// PostgreSQL attaches view dependencies to _RETURN rules, defaults to
// pg_attrdef and checks to pg_constraint. Map them to the planner's keys.
// Include automatic trigger dependencies: DROP VIEW would silently erase one.
const removalReaders = `WITH RECURSIVE targets(cls,id) AS (
 SELECT $1::oid,$2::oid
 UNION SELECT d.classid,d.objid FROM pg_depend d JOIN targets t ON (d.refclassid,d.refobjid)=(t.cls,t.id)
 WHERE d.classid='pg_type'::regclass AND d.deptype IN ('i','a')
)
SELECT DISTINCT CASE WHEN v.relkind='v' THEN 'view' WHEN p.prokind='f' THEN 'function'
 WHEN t.oid IS NOT NULL THEN 'trigger' WHEN a.oid IS NOT NULL THEN 'column' WHEN k.contype='c' THEN 'check' ELSE '' END,
 coalesce(n.nspname,''),coalesce(v.relname,p.proname,c.relname,''),
 coalesce(t.tgname::text,att.attname::text,k.conname::text,'('||oidvectortypes(p.proargtypes)||')',''),
 pg_describe_object(d.classid,d.objid,d.objsubid)
FROM targets x JOIN pg_depend d ON (d.refclassid,d.refobjid)=(x.cls,x.id)
LEFT JOIN pg_rewrite r ON d.classid='pg_rewrite'::regclass AND d.objid=r.oid AND r.rulename='_RETURN'
LEFT JOIN pg_class v ON v.oid=r.ev_class
LEFT JOIN pg_proc p ON d.classid='pg_proc'::regclass AND d.objid=p.oid
LEFT JOIN pg_trigger t ON d.classid='pg_trigger'::regclass AND d.objid=t.oid
LEFT JOIN pg_attrdef a ON d.classid='pg_attrdef'::regclass AND d.objid=a.oid
LEFT JOIN pg_attribute att ON att.attrelid=a.adrelid AND att.attnum=a.adnum
LEFT JOIN pg_constraint k ON d.classid='pg_constraint'::regclass AND d.objid=k.oid
LEFT JOIN pg_class c ON c.oid=coalesce(t.tgrelid,a.adrelid,k.conrelid)
LEFT JOIN pg_namespace n ON n.oid=coalesce(v.relnamespace,p.pronamespace,c.relnamespace)
WHERE (d.deptype='n' OR t.oid IS NOT NULL AND d.deptype='a')
 AND NOT ($1='pg_class'::regclass AND coalesce(r.ev_class,0)=$2)
 AND (d.classid,d.objid)<>($1,$2) ORDER BY 1,2,3,4,5`

func bindRemovals(ctx context.Context, q engine.Querier, o *migrate.DefinitionOwnership) ([]int64, error) {
	if o == nil || slices.Equal(o.Previous, o.Declared) {
		return nil, nil
	}
	var removedTriggers []int64
	prior := o.Drops
	o.Drops = nil
	err := withEmptySearchPath(ctx, q, func(q engine.Querier) error {
		for _, key := range o.Previous {
			// Atlas already diffs whole tables and enums.
			if key.Kind == "table" || key.Kind == "enum" || slices.Contains(o.Declared, key) || slices.Contains(o.Shared, key) {
				continue
			}
			drop := migrate.DefinitionDrop{DefinitionKey: key}
			var class, oid int64
			err := q.QueryRowContext(ctx, liveRemoval, key.Kind, o.Schema, key.Name, key.Member).Scan(&class, &oid, &drop.SQL)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if err := readRemovalReaders(ctx, q, o.Schema, class, oid, &drop); err != nil {
				return err
			}
			for _, before := range prior {
				if key != before.DefinitionKey {
					continue
				}
				if drop.SQL != before.SQL {
					return fmt.Errorf("%s changed since preview; plan again", dropSQL(o.Schema, key))
				}
				// DROP VIEW would silently take a newly attached trigger with it.
				for _, reader := range drop.Readers {
					if !slices.Contains(before.Readers, reader) {
						return blockedRemoval(o.Schema, key, reader)
					}
				}
			}
			if key.Kind == "trigger" {
				removedTriggers = append(removedTriggers, oid)
			}
			o.Drops = append(o.Drops, drop)
		}
		return nil
	})
	return removedTriggers, err
}

// The shadow may have copied an omitted overload to resolve a call. Even a
// new or rewritten reader must not bind to an object about to disappear.
func checkRemovedInputs(ctx context.Context, shadow engine.Querier, o *migrate.DefinitionOwnership) error {
	if o == nil || len(o.Drops) == 0 {
		return nil
	}
	bound := *o
	bound.Drops = nil
	if _, err := bindRemovals(ctx, shadow, &bound); err != nil {
		return err
	}
	for _, drop := range bound.Drops {
		for _, reader := range drop.Readers {
			if !slices.ContainsFunc(bound.Drops, func(d migrate.DefinitionDrop) bool { return d.DefinitionKey == reader }) {
				return blockedRemoval(o.Schema, drop.DefinitionKey, reader)
			}
		}
	}
	return nil
}

func blockedRemoval(schema string, key, reader migrate.DefinitionKey) error {
	return fmt.Errorf("cannot %s: %s %s.%s %s depends on it", dropSQL(schema, key), reader.Kind, schema, reader.Name, reader.Member)
}

func readRemovalReaders(ctx context.Context, q engine.Querier, schema string, class, oid int64, drop *migrate.DefinitionDrop) error {
	rows, err := q.QueryContext(ctx, removalReaders, class, oid)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var reader migrate.DefinitionKey
		var namespace, description string
		if err := rows.Scan(&reader.Kind, &namespace, &reader.Name, &reader.Member, &description); err != nil {
			return err
		}
		if namespace != schema || reader.Kind == "" {
			return fmt.Errorf("cannot %s: %s depends on it", dropSQL(schema, drop.DefinitionKey), description)
		}
		drop.Readers = append(drop.Readers, reader)
	}
	return rows.Err()
}

func dropSQL(schema string, key migrate.DefinitionKey) string {
	name := atlasdriver.NameString(migrate.Name{Schema: schema, Name: key.Name})
	if key.Kind == "trigger" {
		return "DROP TRIGGER " + atlasdriver.QuoteIdent(key.Member) + " ON " + name
	}
	return "DROP " + strings.ToUpper(key.Kind) + " " + name + key.Member
}

// A removed definition must wait for its old readers to disappear or be
// replaced. A reader with no selected change is a blocker, never a rebuild.
func (p *definitionDiff) lowerRemovals(ops []engine.Op, selection []string) ([]engine.Op, error) {
	if len(p.removals) == 0 {
		return ops, nil
	}
	changes := map[migrate.DefinitionKey]migrate.Change{}
	for _, c := range p.Changes() {
		if slices.Contains(selection, c.ID) && c.Action != "add" {
			changes[migrate.DefinitionKey{Kind: c.Kind, Name: c.Object.Name, Member: c.Member}] = c
		}
	}
	var drops []engine.Op
	for _, kind := range []string{"trigger", "view", "function"} {
		for _, c := range p.changes {
			if c.Action != "drop" || c.Kind != kind || !slices.Contains(selection, c.ID) {
				continue
			}
			drop := p.removals[c.ID]
			op := engine.Op{ID: c.ID + "#drop", Change: c.ID, Object: c.Object, Phase: engine.PhaseDrop}
			if kind != "trigger" || changes[migrate.DefinitionKey{Kind: "table", Name: drop.Name}].Action != "drop" {
				op.Statements = []engine.Statement{{SQL: dropSQL(c.Object.Schema, drop.DefinitionKey)}}
			}
			drops = append(drops, op)
		}
	}
	ops = append(drops, ops...)
	for i, op := range ops[:len(drops)] {
		drop := p.removals[op.Change]
		for _, reader := range drop.Readers {
			change := changes[reader]
			if reader.Kind == "trigger" || reader.Kind == "column" || reader.Kind == "check" {
				if table := changes[migrate.DefinitionKey{Kind: "table", Name: reader.Name}]; table.Action == "drop" {
					change = table
				}
			}
			if change.ID == "" {
				return nil, blockedRemoval(op.Object.Schema, drop.DefinitionKey, reader)
			}
			for _, other := range ops {
				if other.Change == change.ID {
					ops[i].Requires = append(ops[i].Requires, other.ID)
				}
			}
		}
	}
	return ops, nil
}
