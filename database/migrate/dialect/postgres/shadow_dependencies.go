package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/internal/pgview"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	"github.com/flanksource/sqlglot-go/sqlglot"
	"github.com/lib/pq"
)

// Only catalog addresses cross the discovery boundary. In particular, a view's
// relations are dependencies of its rewrite rule, not of its pg_class row.
const dependencySQL = `WITH RECURSIVE
edges(cls,obj,ref,id) AS (
 SELECT coalesce(CASE WHEN r.oid IS NOT NULL THEN 'pg_class'::regclass END,d.classid),coalesce(r.ev_class,d.objid),d.refclassid,d.refobjid
 FROM pg_depend d LEFT JOIN pg_rewrite r ON d.classid='pg_rewrite'::regclass AND d.objid=r.oid AND r.rulename='_RETURN'
 WHERE d.deptype IN ('n','e') AND d.refobjid>=16384
 UNION ALL SELECT 'pg_type'::regclass,oid,'pg_class'::regclass,typrelid FROM pg_type WHERE typrelid>=16384
 UNION ALL SELECT 'pg_type'::regclass,oid,'pg_type'::regclass,typelem FROM pg_type WHERE typelem>=16384
), seeds(cls,obj) AS (
 SELECT 'pg_class'::regclass,oid FROM pg_class WHERE oid=ANY($1::oid[])
 UNION ALL SELECT 'pg_proc'::regclass,oid FROM pg_proc WHERE oid=ANY($2::oid[])
 UNION ALL SELECT 'pg_type'::regclass,oid FROM pg_type WHERE oid=ANY($3::oid[])
), deps(cls,obj) AS (
 SELECT * FROM seeds
 UNION SELECT e.ref,e.id FROM deps d JOIN edges e ON (e.cls,e.obj)=(d.cls,d.obj)
 WHERE NOT (d.cls='pg_class'::regclass AND d.obj=ANY($4::oid[]) OR d.cls='pg_proc'::regclass AND d.obj=ANY($5::oid[]) OR d.cls='pg_type'::regclass AND d.obj=ANY($6::oid[]))
), objects AS (
 SELECT d.*,c.relkind,c.relname,t.typtype,t.typname,t.typbasetype,t.typtypmod,p.proname,x.extname,
 n.nspname,format('%I.%I',n.nspname,coalesce(c.relname,t.typname,p.proname,x.extname)) AS name
 FROM deps d
 LEFT JOIN pg_class c ON d.cls='pg_class'::regclass AND c.oid=d.obj
 LEFT JOIN pg_proc p ON d.cls='pg_proc'::regclass AND p.oid=d.obj AND p.prokind='f'
 LEFT JOIN pg_type t ON d.cls='pg_type'::regclass AND t.oid=d.obj AND t.typtype IN ('d','e')
 LEFT JOIN pg_extension x ON d.cls='pg_extension'::regclass AND x.oid=d.obj
 JOIN pg_namespace n ON n.oid=coalesce(c.relnamespace,p.pronamespace,t.typnamespace,x.extnamespace)
 WHERE d.obj>=16384 AND NOT EXISTS (SELECT FROM pg_depend m WHERE m.classid=d.cls AND m.objid=d.obj AND m.deptype='e')
 AND NOT (d.cls='pg_class'::regclass AND d.obj=ANY($4::oid[]) OR d.cls='pg_proc'::regclass AND d.obj=ANY($5::oid[]) OR d.cls='pg_type'::regclass AND d.obj=ANY($6::oid[]))
)
SELECT nspname, name, CASE
 WHEN extname IS NOT NULL THEN format('CREATE EXTENSION IF NOT EXISTS %I WITH SCHEMA %I',extname,nspname)
 WHEN typtype='e' THEN format('CREATE TYPE %s AS ENUM (%s)',name,(SELECT string_agg(quote_literal(enumlabel),',' ORDER BY enumsortorder) FROM pg_enum WHERE enumtypid=obj))
 WHEN typtype='d' THEN format('CREATE DOMAIN %s AS %s',name,format_type(typbasetype,typtypmod))
 WHEN relkind='S' THEN 'CREATE SEQUENCE '||name
 WHEN relkind IN ('v','m') THEN format('CREATE VIEW %s AS %s',name,pg_get_viewdef(obj,false))
 WHEN proname IS NOT NULL THEN pg_get_functiondef(obj)
 WHEN relkind IN ('r','p','c','f') THEN format('CREATE %s %s (%s)',CASE WHEN relkind='c' THEN 'TYPE' ELSE 'TABLE' END,name||CASE WHEN relkind='c' THEN ' AS' ELSE '' END,
 (SELECT string_agg(format('%I %s',attname,format_type(atttypid,atttypmod)),', ' ORDER BY attnum) FROM pg_attribute WHERE attrelid=obj AND attnum>0 AND NOT attisdropped)) END
 FROM objects ORDER BY extname NULLS LAST,typtype NULLS LAST,relkind='v',name,obj`

type shadowDDL struct{ name, sql string }
type shadowSchema struct {
	tx                                               *sql.Tx
	live                                             engine.Querier
	relations, functions, types                      []int64
	managedRelations, managedFunctions, managedTypes []int64
	installed                                        map[string]bool
}

// Find every visible overload, including the ones omitted from HCL. Resolve
// names on the target before clearing search_path for catalog deparsing.
func (s *shadowSchema) discover(ctx context.Context, desired migrate.Schema, ddl []shadowDDL) error {
	var relations, calls, types, managed, signatures, enums []string
	add := func(n migrate.Name) { relations = append(relations, atlasdriver.NameString(n)) }
	for _, t := range desired.Tables {
		managed = append(managed, atlasdriver.NameString(t.Name))
	}
	for _, d := range desired.Definitions {
		for _, dep := range d.Dependencies {
			add(dep)
		}
		switch {
		case d.View != nil:
			managed = append(managed, atlasdriver.NameString(d.Name))
		case d.Function != nil:
			signatures = append(signatures, functionSignature(d))
			calls = append(calls, d.Name.Name)
			if d.Function.Language == "SQL" {
				pgview.SQLReferences(d.Name.Schema, d.SQL, desired.Tables, add, func(n migrate.Name, _ []string) { calls = append(calls, n.Name) })
			}
		case d.Kind == "enum":
			enums = append(enums, atlasdriver.NameString(d.Name))
		}
	}
	var schemas, literals []string
	for _, stmt := range ddl {
		tokens, err := sqlglot.Tokenize(stmt.sql, "postgres")
		if err != nil {
			return err
		}
		for i, t := range tokens {
			if t.Type == sqlglot.TokSTRING {
				literals = append(literals, t.Text)
				continue
			}
			name := t.Text
			if t.Type != sqlglot.TokIDENTIFIER {
				name = strings.ToLower(name)
			}
			types = append(types, name)
			if i+1 < len(tokens) {
				switch tokens[i+1].Type {
				case sqlglot.TokL_PAREN:
					calls = append(calls, name)
				case sqlglot.TokDOT:
					schemas = append(schemas, name)
				}
			}
		}
	}
	const lookup = `WITH ns AS (SELECT oid FROM pg_namespace WHERE nspname=ANY(current_schemas(false)||$1::name[]))
 SELECT ARRAY(SELECT to_regclass(r)::oid FROM unnest($2::text[]) r WHERE to_regclass(r) IS NOT NULL
 UNION SELECT c.oid FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind='S'
 AND (c.oid::regclass::text=ANY($3::text[]) OR format('%I.%I',n.nspname,c.relname)=ANY($3))),
 ARRAY(SELECT oid FROM pg_proc WHERE proname=ANY($4) AND pronamespace IN (SELECT oid FROM ns)),
 ARRAY(SELECT oid FROM pg_type WHERE typname=ANY($5) AND typnamespace IN (SELECT oid FROM ns)),
 ARRAY(SELECT to_regclass(r)::oid FROM unnest($6::text[]) r WHERE to_regclass(r) IS NOT NULL),
 ARRAY(SELECT to_regprocedure(r)::oid FROM unnest($7::text[]) r WHERE to_regprocedure(r) IS NOT NULL),
 ARRAY(SELECT to_regtype(r)::oid FROM unnest($8::text[]) r WHERE to_regtype(r) IS NOT NULL)`
	return s.live.QueryRowContext(ctx, lookup, pq.Array(schemas), pq.Array(relations), pq.Array(literals),
		pq.Array(calls), pq.Array(types), pq.Array(managed), pq.Array(signatures), pq.Array(enums)).Scan(
		pq.Array(&s.relations), pq.Array(&s.functions), pq.Array(&s.types),
		pq.Array(&s.managedRelations), pq.Array(&s.managedFunctions), pq.Array(&s.managedTypes))
}

func (s *shadowSchema) copyDependencies(ctx context.Context, q engine.Querier, desired []shadowDDL) (returnErr error) {
	rows, err := q.QueryContext(ctx, dependencySQL, pq.Array(s.relations), pq.Array(s.functions), pq.Array(s.types),
		pq.Array(s.managedRelations), pq.Array(s.managedFunctions), pq.Array(s.managedTypes))
	if err != nil {
		return fmt.Errorf("read shadow dependencies: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	var pending []shadowDDL
	for rows.Next() {
		var ns, name, ddl string
		if err := rows.Scan(&ns, &name, &ddl); err != nil {
			return err
		}
		if s.installed[ddl] {
			continue
		}
		if !s.installed[ns] {
			if _, err := s.tx.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS "+atlasdriver.QuoteIdent(ns)); err != nil {
				return err
			}
			s.installed[ns] = true
		}
		s.installed[ddl] = true
		pending = append(pending, shadowDDL{name, ddl})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Bind views only after installing overloads. An implicit cast could
	// otherwise bind a call to an existing overload before an exact match.
	pending = append(pending, desired...)
	isView := func(d shadowDDL) bool { return strings.HasPrefix(d.sql, "CREATE VIEW ") }
	slices.SortStableFunc(pending, func(a, b shadowDDL) int {
		if isView(a) == isView(b) {
			return 0
		}
		if isView(a) {
			return 1
		}
		return -1
	})
	return s.create(ctx, pending)
}

// PostgreSQL resolves forward references, including dependencies introduced
// by the desired SQL that do not yet exist in pg_depend. Retry only while
// another statement made progress, and never allow a second SQL statement.
func (s *shadowSchema) create(ctx context.Context, pending []shadowDDL) error {
	for len(pending) > 0 {
		var first error
		retry := pending[:0]
		for _, d := range pending {
			if _, err := s.tx.ExecContext(ctx, "SAVEPOINT bind"); err != nil {
				return err
			}
			stmt, err := s.tx.PrepareContext(ctx, d.sql)
			if err == nil {
				_, err = stmt.ExecContext(ctx)
				err = errors.Join(err, stmt.Close())
			}
			if err != nil {
				if strings.HasPrefix(d.sql, "CREATE EXTENSION") {
					return fmt.Errorf("shadow requires extension %s; supply --shadow-database-url with it installed: %w", d.name, err)
				}
				if first == nil {
					first = fmt.Errorf("create %s in shadow: %w", d.name, err)
				}
				if _, e := s.tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT bind"); e != nil {
					return errors.Join(first, e)
				}
				retry = append(retry, d)
			}
			if _, err := s.tx.ExecContext(ctx, "RELEASE SAVEPOINT bind"); err != nil {
				return err
			}
		}
		if len(retry) == len(pending) {
			return first
		}
		pending = retry
	}
	return nil
}
