package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"ariga.io/atlas/sql/schema"
	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/changeset"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	"github.com/lib/pq"
)

// Forcing marks the changes PostgreSQL refuses while a view reads what they
// change. A column type change forces the views to be dropped and re-created
// around it. A column or table drop forces nothing to be re-created, since the
// views cannot exist without it: it is marked so Dependents finds those views
// and the plan can refuse them before anything runs.
func (backend) Forcing(set *changeset.Set, changes []schema.Change) ([]engine.Forcing, error) {
	var out []engine.Forcing
	for _, c := range changes {
		var found []engine.Forcing
		var err error
		switch c := c.(type) {
		case *schema.ModifyTable:
			found, err = columnForcings(set, c)
		case *schema.DropTable:
			found, err = tableForcing(set, c)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	return out, nil
}

func columnForcings(set *changeset.Set, m *schema.ModifyTable) ([]engine.Forcing, error) {
	var out []engine.Forcing
	for _, child := range m.Changes {
		var column string
		var dropped engine.DroppedKind
		switch child := child.(type) {
		case *schema.ModifyColumn:
			if !child.Change.Is(schema.ChangeType) {
				continue
			}
			column = child.To.Name
		case *schema.DropColumn:
			column, dropped = child.C.Name, engine.DroppedColumn
		default:
			continue
		}
		if m.T.Schema == nil {
			return nil, fmt.Errorf("table %q has no schema", m.T.Name)
		}
		ids, err := set.Lookup(child)
		if err != nil {
			return nil, err
		}
		ref := engine.ColumnRef{Table: migrate.Name{Schema: m.T.Schema.Name, Name: m.T.Name}, Column: column, Dropped: dropped}
		out = append(out, engine.Forcing{Change: ids[0], Columns: []engine.ColumnRef{ref}})
	}
	return out, nil
}

// tableForcing marks a table drop by every column of the table and by the table
// itself, which a view that reads no column (count(*)) depends on.
func tableForcing(set *changeset.Set, drop *schema.DropTable) ([]engine.Forcing, error) {
	if drop.T.Schema == nil {
		return nil, fmt.Errorf("table %q has no schema", drop.T.Name)
	}
	ids, err := set.Lookup(drop)
	if err != nil {
		return nil, err
	}
	table := migrate.Name{Schema: drop.T.Schema.Name, Name: drop.T.Name}
	refs := []engine.ColumnRef{{Table: table, Dropped: engine.DroppedTable}}
	for _, col := range drop.T.Columns {
		refs = append(refs, engine.ColumnRef{Table: table, Column: col.Name, Dropped: engine.DroppedTable})
	}
	return []engine.Forcing{{Change: ids[0], Columns: refs}}, nil
}

// dependentReaders returns every view, materialized view and function that
// transitively reads one of the given columns, with the index of that column,
// whether it reads it directly, and the names it reads directly. In refs,
// (cls, obj) is the reader, a view's pg_class row or a function's pg_proc row,
// and rel the relation it refers to, also when it only uses the relation's row
// type or an array of it. PostgreSQL records nothing for what a function body
// held as a string reads.
const dependentReaders = `
WITH RECURSIVE targets(idx, rel, col, routine) AS (VALUES %s),
refs(cls, obj, refcls, refobj, refsub, rel) AS (
  SELECT * FROM (
    SELECT CASE WHEN r.oid IS NULL THEN d.classid ELSE 'pg_class'::regclass::oid END AS cls, COALESCE(r.ev_class, d.objid) AS obj,
      d.refclassid AS refcls, d.refobjid AS refobj, d.refobjsubid AS refsub,
      CASE WHEN d.refclassid = 'pg_class'::regclass THEN d.refobjid ELSE COALESCE(NULLIF(t.typrelid, 0), e.typrelid, 0) END AS rel
    FROM pg_depend d
    LEFT JOIN pg_rewrite r ON d.classid = 'pg_rewrite'::regclass AND r.oid = d.objid
    LEFT JOIN pg_type t ON d.refclassid = 'pg_type'::regclass AND t.oid = d.refobjid
    LEFT JOIN pg_type e ON e.oid = t.typelem
    WHERE d.classid IN ('pg_rewrite'::regclass, 'pg_proc'::regclass)
      AND d.refclassid IN ('pg_class'::regclass, 'pg_type'::regclass, 'pg_proc'::regclass)
  ) x WHERE NOT (refcls = cls AND refobj = obj)
),
readers(cls, obj, schema, name, kind, identity) AS (
  SELECT 'pg_class'::regclass::oid, c.oid, n.nspname::text, c.relname::text, c.relkind::text, c.relname::text
  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('v', 'm')
  UNION ALL
  SELECT 'pg_proc'::regclass::oid, p.oid, n.nspname::text, p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')', 'f',
    p.proname || '(' || oidvectortypes(p.proargtypes) || ')'
  FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
),
deps(cls, obj, idx, direct) AS (
  SELECT refs.cls, refs.obj, t.idx, true
  FROM targets t
  JOIN pg_class c ON c.oid = to_regclass(t.rel)
  LEFT JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = t.col AND NOT a.attisdropped
  JOIN refs ON refs.rel = c.oid AND ((c.relkind = 'v' AND t.col = '') OR refs.refsub = COALESCE(a.attnum, 0))
  WHERE t.routine = '' AND (t.col = '' OR a.attnum IS NOT NULL)
  UNION
  SELECT refs.cls, refs.obj, t.idx, true FROM targets t
  JOIN pg_namespace n ON t.routine <> '' AND n.nspname=(parse_ident(t.rel))[1]
  JOIN pg_proc p ON p.pronamespace=n.oid AND p.proname=(parse_ident(t.rel))[2] AND '('||p.proargtypes::text||')'=t.routine
  JOIN refs ON refs.refcls='pg_proc'::regclass AND refs.refobj=p.oid
  UNION
  SELECT refs.cls, refs.obj, deps.idx, false
  FROM deps
  JOIN refs ON (deps.cls = 'pg_class'::regclass AND refs.rel = deps.obj) OR (refs.refcls = deps.cls AND refs.refobj = deps.obj)
)
SELECT d.obj, r.schema, r.name, r.kind, d.idx, r.identity, bool_or(d.direct),
  (SELECT jsonb_agg(DISTINCT jsonb_build_object('schema', COALESCE(n.nspname::text, f.schema), 'name', COALESCE(c.relname::text, f.name)))
   FROM refs
   LEFT JOIN pg_class c ON c.oid = refs.rel LEFT JOIN pg_namespace n ON n.oid = c.relnamespace
   LEFT JOIN readers f ON f.kind = 'f' AND f.cls = refs.refcls AND f.obj = refs.refobj
   WHERE refs.cls = d.cls AND refs.obj = d.obj AND (c.oid IS NOT NULL OR f.obj IS NOT NULL))::text
FROM deps d JOIN readers r ON r.cls = d.cls AND r.obj = d.obj
GROUP BY d.cls, d.obj, 2, 3, 4, 5, 6
ORDER BY 2, 3, 5`

// readerRef is a live view, materialized view or function.
type readerRef struct {
	oid int64
	// name holds a function's argument types too: "total(integer)".
	// kind is pg_class.relkind of a view ('v', 'm'), or 'f'.
	schema, name, kind string
	// identity omits parameter names and modes, unlike the diagnostic name.
	identity string
}

func (r readerRef) table() migrate.Name { return migrate.Name{Schema: r.schema, Name: r.name} }

// Dependents lists the views and functions that read the forcing columns, with
// the statements that re-create each. One that reads a dropped column or table
// directly carries a Refusal instead: it cannot be re-created once what it reads
// is gone, so the plan fails before anything runs and the reason holds the
// definition to save. It also lists the triggers that read the forcing columns,
// refused unless declared. Offline there are none: the catalog is the only place these
// dependencies are recorded.
func (backend) Dependents(ctx context.Context, q engine.Querier, _ migrate.Schema, columns []engine.ColumnRef) ([]engine.Dependent, error) {
	if q == nil || len(columns) == 0 {
		return nil, nil
	}
	var readers []engine.Dependent
	err := withEmptySearchPath(ctx, q, func(q engine.Querier) (err error) {
		readers, err = readerDependents(ctx, q, columns)
		return err
	})
	if err != nil {
		return nil, err
	}
	triggers, err := triggerDependents(ctx, q, columns)
	return append(readers, triggers...), err
}

func readerDependents(ctx context.Context, q engine.Querier, columns []engine.ColumnRef) ([]engine.Dependent, error) {
	found, err := findReaders(ctx, q, columns)
	if err != nil {
		return nil, err
	}
	out := make([]engine.Dependent, 0, len(found.refs))
	for _, r := range found.refs {
		kind := engine.DependentView
		var stmts []string
		var refusal string
		var err error
		if r.kind == "f" {
			kind = engine.DependentFunction
			stmts, refusal, err = captureFunction(ctx, q, r)
		} else {
			stmts, err = captureView(ctx, q, r)
		}
		if err != nil {
			return nil, err
		}
		table := r.table()
		if r.kind == "f" && slices.ContainsFunc(found.on[table], func(c engine.ColumnRef) bool { return c.Function != "" }) {
			return nil, fmt.Errorf("cannot rebuild function: dependent function %s.%s would have to be dropped", r.schema, r.name)
		}
		definition := strings.Join(stmts, ";\n")
		dep := engine.Dependent{Kind: kind, Table: table, Name: r.identity, On: found.on[table], Reads: found.reads[table], Definition: definition, Refusal: refusal}
		if read, ok := found.dropped[table]; ok && definition != "" {
			dep.Refusal = droppedRefusal(kind, table, read, definition)
		} else if slices.ContainsFunc(dep.On, func(c engine.ColumnRef) bool { return c.Column == "" && c.Dropped == "" }) {
			// An intervening declared view is being rewritten to release the
			// dropped column. Its readers are rebuilt around that view instead.
			dep.On = slices.DeleteFunc(dep.On, func(c engine.ColumnRef) bool { return c.Dropped != "" })
		}
		out = append(out, dep)
	}
	return out, nil
}

// droppedRefusal names the view or function, what it reads that is dropped, and the
// statements that re-create it as it is now.
func droppedRefusal(kind engine.DependentKind, reader migrate.Name, read engine.ColumnRef, definition string) string {
	table := read.Table.Schema + "." + read.Table.Name
	what := "table " + table
	switch {
	case read.Dropped == engine.DroppedColumn:
		what = fmt.Sprintf("column %s of table %s", read.Column, table)
	case read.Column != "":
		what = fmt.Sprintf("column %s of table %s, which is dropped with it", read.Column, table)
	}
	return fmt.Sprintf("%s %s.%s reads %s, which the plan drops, so the %s cannot be re-created afterwards; save its definition and drop the %s first: %s",
		kind, reader.Schema, reader.Name, what, kind, kind, definition)
}

type foundReaders struct {
	refs []readerRef
	// on lists the forcing columns each reader depends on, as the engine passed them.
	on map[migrate.Name][]engine.ColumnRef
	// dropped names a dropped column or table each reader reads directly.
	dropped map[migrate.Name]engine.ColumnRef
	// reads names every relation and function each reader reads directly.
	reads map[migrate.Name][]migrate.Name
}

func findReaders(ctx context.Context, q engine.Querier, columns []engine.ColumnRef) (_ foundReaders, returnErr error) {
	values := make([]string, len(columns))
	args := make([]any, 0, 4*len(columns))
	for i, c := range columns {
		values[i] = fmt.Sprintf("($%d::int, $%d::text, $%d::text, $%d::text)", 4*i+1, 4*i+2, 4*i+3, 4*i+4)
		args = append(args, i, atlasdriver.NameString(c.Table), c.Column, c.Function)
	}
	rows, err := q.QueryContext(ctx, fmt.Sprintf(dependentReaders, strings.Join(values, ", ")), args...)
	if err != nil {
		return foundReaders{}, fmt.Errorf("inspect view and function dependencies: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	found := foundReaders{on: map[migrate.Name][]engine.ColumnRef{}, dropped: map[migrate.Name]engine.ColumnRef{}, reads: map[migrate.Name][]migrate.Name{}}
	for rows.Next() {
		var r readerRef
		var idx int
		var direct bool
		var readsJSON string
		if err := rows.Scan(&r.oid, &r.schema, &r.name, &r.kind, &idx, &r.identity, &direct, &readsJSON); err != nil {
			return foundReaders{}, err
		}
		name := r.table()
		if _, seen := found.on[name]; !seen {
			found.refs = append(found.refs, r)
			var reads []migrate.Name
			if err := json.Unmarshal([]byte(readsJSON), &reads); err != nil {
				return foundReaders{}, fmt.Errorf("read what %s.%s depends on: %w", r.schema, r.name, err)
			}
			found.reads[name] = reads
		}
		found.on[name] = append(found.on[name], columns[idx])
		if columns[idx].Dropped != "" && direct {
			if _, seen := found.dropped[name]; !seen {
				found.dropped[name] = columns[idx]
			}
		}
	}
	return found, rows.Err()
}

const (
	captureViewSQL = `SELECT pg_get_viewdef(c.oid, true), pg_get_userbyid(c.relowner), COALESCE(obj_description(c.oid, 'pg_class'), ''),
 COALESCE(array_to_string(c.reloptions, ','), '')
 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relname = $2`
	viewColumnsSQL = `SELECT a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = $1 AND c.relname = $2 AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum`
	captureIndexesSQL = `SELECT indexdef FROM pg_indexes WHERE schemaname = $1 AND tablename = $2 ORDER BY indexname`
	captureGrantsSQL  = `SELECT CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_get_userbyid(a.grantee) END, a.privilege_type || x.col, a.is_grantable,
 CASE WHEN a.grantor <> c.relowner THEN pg_get_userbyid(a.grantor) ELSE '' END
 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace CROSS JOIN LATERAL (
   SELECT c.relacl AS acl, '' AS col
   UNION ALL SELECT attacl, format(' (%I)', attname) FROM pg_attribute WHERE attrelid = c.oid AND NOT attisdropped
 ) x CROSS JOIN LATERAL aclexplode(x.acl) a
 WHERE n.nspname = $1 AND c.relname = $2 ORDER BY x.col, 1, 2`

	// captureViewPartsSQL writes what is attached to a view besides its body.
	// PostgreSQL cannot disable a trigger or rule of a view, so there is no
	// such state to keep.
	captureViewPartsSQL = `
WITH v AS (SELECT c.oid, format('%I.%I', n.nspname, c.relname) AS name FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relname = $2)
SELECT s FROM (
  SELECT 1 AS part, a.attname::text AS key, format('ALTER VIEW %s ALTER COLUMN %I SET DEFAULT %s', v.name, a.attname, pg_get_expr(d.adbin, d.adrelid)) AS s
  FROM v JOIN pg_attrdef d ON d.adrelid = v.oid JOIN pg_attribute a ON a.attrelid = v.oid AND a.attnum = d.adnum
  UNION ALL
  SELECT 2, a.attname::text, format('COMMENT ON COLUMN %s.%I IS %L', v.name, a.attname, col_description(v.oid, a.attnum))
  FROM v JOIN pg_attribute a ON a.attrelid = v.oid AND a.attnum > 0 WHERE col_description(v.oid, a.attnum) IS NOT NULL
  UNION ALL
  SELECT 3, r.rulename::text, rtrim(pg_get_ruledef(r.oid), ';') FROM v JOIN pg_rewrite r ON r.ev_class = v.oid WHERE r.rulename <> '_RETURN'
  UNION ALL
  SELECT 4, r.rulename::text, format('COMMENT ON RULE %I ON %s IS %L', r.rulename, v.name, obj_description(r.oid, 'pg_rewrite'))
  FROM v JOIN pg_rewrite r ON r.ev_class = v.oid WHERE obj_description(r.oid, 'pg_rewrite') IS NOT NULL
  UNION ALL
  SELECT 5, t.tgname::text, pg_get_triggerdef(t.oid) FROM v JOIN pg_trigger t ON t.tgrelid = v.oid WHERE NOT t.tgisinternal
  UNION ALL
  SELECT 6, t.tgname::text, format('COMMENT ON TRIGGER %I ON %s IS %L', t.tgname, v.name, obj_description(t.oid, 'pg_trigger'))
  FROM v JOIN pg_trigger t ON t.tgrelid = v.oid WHERE NOT t.tgisinternal AND obj_description(t.oid, 'pg_trigger') IS NOT NULL
) parts WHERE part < 5 OR key <> ALL(coalesce($3::text[],'{}')) ORDER BY part, key`
)

// captureView reads everything needed to re-create a view as it was: its
// body, then owner, options, indexes (materialized views), comment, column
// defaults and comments, rules, triggers and grants.
func captureView(ctx context.Context, q engine.Querier, v readerRef) ([]string, error) {
	var body, owner, comment, options string
	rows, err := q.QueryContext(ctx, captureViewSQL, v.schema, v.name)
	if err != nil {
		return nil, fmt.Errorf("capture view %s.%s: %w", v.schema, v.name, err)
	}
	if rows.Next() {
		err = rows.Scan(&body, &owner, &comment, &options)
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("capture view %s.%s: %w", v.schema, v.name, err)
	}
	if body == "" {
		return nil, fmt.Errorf("capture view %s.%s: not found", v.schema, v.name)
	}
	columns, err := queryStrings(ctx, q, viewColumnsSQL, v.schema, v.name)
	if err != nil {
		return nil, fmt.Errorf("capture columns of %s.%s: %w", v.schema, v.name, err)
	}
	quoted := make([]string, len(columns))
	for i, c := range columns {
		quoted[i] = atlasdriver.QuoteIdent(c)
	}
	name := atlasdriver.NameString(v.table())
	keyword, suffix := "VIEW", ""
	if v.kind == "m" {
		// Its rows are the application's to fill: the query runs its owner's
		// functions and may depend on a role or session setting we do not know.
		keyword, suffix = "MATERIALIZED VIEW", " WITH NO DATA"
	}
	create := fmt.Sprintf("CREATE %s %s (%s)%s%s%s", keyword, name, strings.Join(quoted, ", "), bodyMarker, strings.TrimSuffix(strings.TrimSpace(body), ";"), suffix)
	stmts := []string{create, fmt.Sprintf("ALTER %s %s OWNER TO %s", keyword, name, atlasdriver.QuoteIdent(owner))}
	if options != "" {
		stmts = append(stmts, fmt.Sprintf("ALTER %s %s SET (%s)", keyword, name, options))
	}
	if v.kind == "m" {
		indexes, err := queryStrings(ctx, q, captureIndexesSQL, v.schema, v.name)
		if err != nil {
			return nil, fmt.Errorf("capture indexes of %s.%s: %w", v.schema, v.name, err)
		}
		stmts = append(stmts, indexes...)
	}
	if comment != "" {
		stmts = append(stmts, fmt.Sprintf("COMMENT ON %s %s IS '%s'", keyword, name, strings.ReplaceAll(comment, "'", "''")))
	}
	return viewAttachments(ctx, q, v, stmts, nil)
}

func viewAttachments(ctx context.Context, q engine.Querier, v readerRef, stmts []string, triggers []string) ([]string, error) {
	name := atlasdriver.NameString(v.table())
	parts, err := queryStrings(ctx, q, captureViewPartsSQL, v.schema, v.name, pq.Array(triggers))
	if err != nil {
		return nil, fmt.Errorf("capture triggers, rules and columns of %s.%s: %w", v.schema, v.name, err)
	}
	stmts = append(stmts, parts...)
	grants, err := captureGrants(ctx, q, name, captureGrantsSQL, v.schema, v.name)
	if err != nil {
		return nil, fmt.Errorf("capture grants of %s.%s: %w", v.schema, v.name, err)
	}
	return append(stmts, grants...), nil
}

// captureGrants writes a GRANT on target for each grantee, privilege and
// grantable flag that query returns.
func captureGrants(ctx context.Context, q engine.Querier, target, query string, args ...any) (_ []string, returnErr error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	var out []string
	for rows.Next() {
		var grantee, privilege, delegatedBy string
		var grantable bool
		if err := rows.Scan(&grantee, &privilege, &grantable, &delegatedBy); err != nil {
			return nil, err
		}
		// Replaying as the owner would sever the original grant chain and
		// leave access in place after revocation from the grantor.
		if delegatedBy != "" {
			return nil, fmt.Errorf("cannot rebuild %s: %s granted %s to %s; cannot preserve the grantor", target, delegatedBy, privilege, grantee)
		}
		stmt := fmt.Sprintf("GRANT %s ON %s TO %s", privilege, target, quoteGrantee(grantee))
		if grantable {
			stmt += " WITH GRANT OPTION"
		}
		out = append(out, stmt)
	}
	return out, rows.Err()
}

func quoteGrantee(name string) string {
	if name == "PUBLIC" {
		return name
	}
	return atlasdriver.QuoteIdent(name)
}

func queryStrings(ctx context.Context, q engine.Querier, query string, args ...any) (_ []string, returnErr error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
