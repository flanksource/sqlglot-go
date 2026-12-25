package postgres

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	"github.com/lib/pq"
)

// Only ordinary objects in this schema are declarative. A function's identity
// includes input types, never argument names, defaults or OUT parameters.
const liveDefinitions = `WITH objects(cls,id,kind,name,member) AS (
 SELECT 'pg_proc'::regclass,p.oid,'function',p.proname,'('||oidvectortypes(p.proargtypes)||')'
 FROM pg_proc p WHERE p.pronamespace=to_regnamespace(quote_ident($1)) AND p.prokind='f'
 UNION ALL
 SELECT 'pg_class'::regclass,c.oid,CASE WHEN c.relkind='v' THEN 'view' ELSE 'table' END,c.relname,''
 FROM pg_class c WHERE c.relnamespace=to_regnamespace(quote_ident($1)) AND (c.relkind='v' OR $2 AND c.relkind IN ('r','p'))
 UNION ALL
 SELECT 'pg_type'::regclass,t.oid,'enum',t.typname,'' FROM pg_type t
 WHERE $2 AND t.typnamespace=to_regnamespace(quote_ident($1)) AND t.typtype='e'
 UNION ALL
 SELECT 'pg_trigger'::regclass,t.oid,'trigger',c.relname,t.tgname
 FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid
 WHERE c.relnamespace=to_regnamespace(quote_ident($1)) AND NOT t.tgisinternal AND t.tgparentid=0
)
SELECT cls::oid,id,kind,name,member FROM objects WHERE NOT EXISTS (
 SELECT FROM pg_depend WHERE classid=cls AND objid=id AND deptype='e') ORDER BY kind,name,member`

type catalogObject struct {
	migrate.DefinitionKey
	class, oid int64
}

func catalog(ctx context.Context, q engine.Querier, schema string, tables bool) ([]catalogObject, error) {
	rows, err := q.QueryContext(ctx, liveDefinitions, schema, tables)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	var objects []catalogObject
	for rows.Next() {
		var o catalogObject
		if err := rows.Scan(&o.class, &o.oid, &o.Kind, &o.Name, &o.Member); err != nil {
			return nil, err
		}
		objects = append(objects, o)
	}
	return objects, rows.Err()
}

// RemovalScope describes which declarations the bundle supplies.
type RemovalScope struct {
	Definitions, GuardSQL, GuardHCL bool
}

func excluded(patterns []string, names ...string) bool {
	for _, pattern := range patterns {
		for _, name := range names {
			if match, _ := path.Match(pattern, name); match {
				return true
			}
		}
	}
	return false
}

// DROP TABLE silently removes triggers, even without CASCADE.
func CheckTableDrop(ctx context.Context, db engine.Querier, table migrate.Name, exclude []string) error {
	triggers, err := queryPairs(ctx, db, `SELECT tgname, EXISTS(SELECT FROM pg_depend WHERE classid='pg_trigger'::regclass AND objid=t.oid AND deptype='e')::text
 FROM pg_trigger t WHERE tgrelid=to_regclass($1) AND NOT tgisinternal`, atlasdriver.NameString(table))
	if err != nil {
		return err
	}
	for _, t := range triggers {
		if t[1] == "true" || excluded(exclude, t[0], table.Name+"."+t[0]) {
			return fmt.Errorf("cannot drop table %s: protected trigger %s depends on it", atlasdriver.NameString(table), t[0])
		}
	}
	return nil
}

func (s RemovalScope) AddRemovals(ctx context.Context, db engine.Querier, schema string, desired *migrate.Schema, exclude []string) error {
	if !s.Definitions && !s.GuardHCL {
		return nil
	}
	declared := map[migrate.DefinitionKey]bool{}
	desired.Definitions = slices.DeleteFunc(slices.Clone(desired.Definitions), func(d migrate.Definition) bool {
		key := migrate.DefinitionKey{Kind: d.Kind, Name: d.Name.Name}
		if d.Trigger != nil {
			key.Member = d.Trigger.Name
		}
		declared[key] = true
		return excluded(exclude, key.Name) || d.Trigger != nil && excluded(exclude, key.Member, key.Name+"."+key.Member)
	})
	var live []catalogObject
	if err := withEmptySearchPath(ctx, db, func(q engine.Querier) (err error) {
		live, err = catalog(ctx, q, schema, s.GuardHCL)
		return err
	}); err != nil {
		return err
	}
	for _, o := range live {
		if excluded(exclude, o.Name) || declared[o.DefinitionKey] {
			continue
		}
		if o.Kind == "table" || o.Kind == "enum" {
			return fmt.Errorf("no .hcl files found: refusing to drop %s %s.%s; provide an explicit schema block", o.Kind, schema, o.Name)
		}
		if !s.Definitions {
			continue
		}
		if o.Kind == "trigger" && (excluded(exclude, o.Member, o.Name+"."+o.Member) ||
			slices.ContainsFunc(desired.Tables, func(t migrate.Table) bool { return t.Partial && t.Name.Name == o.Name })) {
			continue
		}
		desired.Definitions = append(desired.Definitions, migrate.Definition{Name: migrate.Name{Schema: schema, Name: o.Name}, Kind: o.Kind, Drop: &migrate.DefinitionDrop{Member: o.Member}})
	}
	if s.GuardSQL {
		if err := keepDeclaredFunctions(ctx, db, desired); err != nil {
			return err
		}
		for _, d := range desired.Definitions {
			if d.Drop != nil {
				return fmt.Errorf("missing or empty definitions directory: refusing to %s; use WithAllowEmptyDefinitions() or --allow-empty-definitions", dropSQL(d))
			}
		}
	}
	return nil
}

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

// SQL declarations only acquire their input signatures after PostgreSQL has
// parsed them in the shadow. HCL signatures are available even in preflight.
func keepDeclaredFunctions(ctx context.Context, q engine.Querier, desired *migrate.Schema) error {
	var declared, candidates []string
	for _, d := range desired.Definitions {
		if d.Function != nil {
			declared = append(declared, functionSignature(d))
		} else if d.Drop != nil && d.Kind == "function" {
			candidates = append(candidates, atlasdriver.NameString(d.Name)+d.Drop.Member)
		}
	}
	if len(declared) == 0 || len(candidates) == 0 {
		return nil
	}
	kept, err := queryStrings(ctx, q, `SELECT sig FROM unnest($1::text[]) sig
 WHERE to_regprocedure(sig) IN (SELECT to_regprocedure(fn) FROM unnest($2::text[]) fn)`, pq.Array(candidates), pq.Array(declared))
	if err != nil {
		return err
	}
	desired.Definitions = slices.DeleteFunc(desired.Definitions, func(d migrate.Definition) bool {
		return d.Drop != nil && d.Kind == "function" && slices.Contains(kept, atlasdriver.NameString(d.Name)+d.Drop.Member)
	})
	return nil
}

// Refresh only the drop targets in the plan, never expand a saved selection.
func bindRemovals(ctx context.Context, q engine.Querier, desired *migrate.Schema, shadow bool) ([]int64, error) {
	var schema string
	drops := map[migrate.DefinitionKey]*migrate.Definition{}
	for i := range desired.Definitions {
		d := &desired.Definitions[i]
		if d.Drop != nil {
			schema = d.Name.Schema
			drops[migrate.DefinitionKey{Kind: d.Kind, Name: d.Name.Name, Member: d.Drop.Member}] = d
		}
	}
	if len(drops) == 0 {
		return nil, nil
	}
	var removedTriggers []int64
	err := withEmptySearchPath(ctx, q, func(q engine.Querier) error {
		objects, err := catalog(ctx, q, schema, false)
		if err != nil {
			return err
		}
		for _, o := range objects {
			d := drops[o.DefinitionKey]
			if d == nil {
				continue
			}
			readers, err := definitionReaders(ctx, q, o, *d)
			if err != nil {
				return err
			}
			// Nothing that remains in the shadow can depend on a drop. On
			// replay a new reader (even an automatic trigger) invalidates it.
			for _, reader := range readers {
				if shadow && drops[reader] == nil || !shadow && d.SQL != "" && !slices.Contains(d.Drop.Readers, reader) {
					return blockedRemoval(*d, reader)
				}
			}
			if shadow {
				continue
			}
			delete(drops, o.DefinitionKey)
			d.Drop = &migrate.DefinitionDrop{Member: o.Member, Readers: readers}
			query := `SELECT pg_get_functiondef($1)`
			switch o.Kind {
			case "trigger":
				removedTriggers = append(removedTriggers, o.oid)
				query = `SELECT pg_get_triggerdef($1)`
			case "view":
				query = `SELECT format('CREATE VIEW %s%s AS %s',oid::regclass,
 coalesce(' WITH ('||array_to_string(reloptions,', ')||')',''),pg_get_viewdef(oid,false)) FROM pg_class WHERE oid=$1`
			}
			before := d.SQL
			if err := q.QueryRowContext(ctx, query, o.oid).Scan(&d.SQL); err != nil {
				return err
			}
			if before != "" && before != d.SQL {
				return fmt.Errorf("%s changed since preview; plan again", dropSQL(*d))
			}
		}
		if !shadow {
			for _, absent := range drops {
				absent.SQL = ""
			}
			desired.Definitions = slices.DeleteFunc(desired.Definitions, func(d migrate.Definition) bool { return d.Drop != nil && d.SQL == "" })
		}
		return nil
	})
	return removedTriggers, err
}

func blockedRemoval(d migrate.Definition, reader migrate.DefinitionKey) error {
	return fmt.Errorf("cannot %s: %s %s.%s %s depends on it", dropSQL(d), reader.Kind, d.Name.Schema, reader.Name, reader.Member)
}

func definitionReaders(ctx context.Context, q engine.Querier, o catalogObject, d migrate.Definition) ([]migrate.DefinitionKey, error) {
	rows, err := q.QueryContext(ctx, removalReaders, o.class, o.oid)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	var readers []migrate.DefinitionKey
	for rows.Next() {
		var reader migrate.DefinitionKey
		var namespace, description string
		if err := rows.Scan(&reader.Kind, &namespace, &reader.Name, &reader.Member, &description); err != nil {
			return nil, err
		}
		if d.Drop == nil {
			if namespace != d.Name.Schema || reader.Kind != "column" && reader.Kind != "check" {
				continue
			}
		} else if namespace != d.Name.Schema || reader.Kind == "" {
			return nil, fmt.Errorf("cannot %s: %s depends on it", dropSQL(d), description)
		}
		readers = append(readers, reader)
	}
	return readers, rows.Err()
}

func dropSQL(d migrate.Definition) string {
	name := atlasdriver.NameString(d.Name)
	if d.Kind == "trigger" {
		return "DROP TRIGGER " + atlasdriver.QuoteIdent(d.Drop.Member) + " ON " + name
	}
	return "DROP " + strings.ToUpper(d.Kind) + " " + name + d.Drop.Member
}

// A removed definition must wait for its old readers to disappear or be
// replaced. A reader with no selected change is a blocker, never a rebuild.
func (p *definitionDiff) lowerRemovals(ops []engine.Op, selection []string) ([]engine.Op, error) {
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
			drop := p.definitions[c.ID]
			op := engine.Op{ID: c.ID + "#drop", Change: c.ID, Object: c.Object, Phase: engine.PhaseDrop}
			if kind != "trigger" || changes[migrate.DefinitionKey{Kind: "table", Name: c.Object.Name}].Action != "drop" {
				op.Statements = []engine.Statement{{SQL: dropSQL(drop)}}
			}
			drops = append(drops, op)
		}
	}
	ops = append(drops, ops...)
	for i, op := range ops[:len(drops)] {
		drop := p.definitions[op.Change]
		for _, reader := range drop.Drop.Readers {
			change := changes[reader]
			if reader.Kind == "trigger" || reader.Kind == "column" || reader.Kind == "check" {
				if table := changes[migrate.DefinitionKey{Kind: "table", Name: reader.Name}]; table.Action == "drop" {
					change = table
				}
			}
			if change.ID == "" {
				return nil, blockedRemoval(drop, reader)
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
