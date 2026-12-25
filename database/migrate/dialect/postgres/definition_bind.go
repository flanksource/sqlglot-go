package postgres

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/lib/pq"
)

func (s *shadowSchema) executeOne(ctx context.Context, sql string) error {
	stmt, err := s.tx.PrepareContext(ctx, sql)
	if err != nil {
		return err
	}
	_, err = stmt.ExecContext(ctx)
	return errors.Join(err, stmt.Close())
}

// Compare catalog addresses around a single CREATE. This identifies the
// exact new overload without parsing argument names, modes or defaults.
func (s *shadowSchema) executeDDL(ctx context.Context, stmt shadowDDL) error {
	d := stmt.definition
	if d == nil || d.CreateSQL == "" || d.Trigger != nil {
		return s.executeOne(ctx, stmt.sql)
	}
	if d.View != nil {
		if err := s.executeOne(ctx, stmt.sql); err != nil {
			return err
		}
		v := *d.View
		d.View = &v
		return s.tx.QueryRowContext(ctx, `SELECT pg_get_viewdef($1::regclass,false)`, atlasdriver.NameString(d.Name)).Scan(&d.SQL)
	}
	var before pq.Int64Array
	if err := s.tx.QueryRowContext(ctx, `SELECT ARRAY(SELECT p.oid FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname=$1 AND p.proname=$2)`, d.Name.Schema, d.Name.Name).Scan(&before); err != nil {
		return err
	}
	if err := s.executeOne(ctx, stmt.sql); err != nil {
		return err
	}
	const read = `SELECT upper(l.lanname),p.prosrc,format_type(p.prorettype,NULL),p.proretset,p.pronargdefaults,
 (SELECT json_agg(json_build_object('type',format_type(a.typ,NULL),'name',p.proargnames[a.i],
 'mode',CASE p.proargmodes[a.i] WHEN 'o' THEN 'OUT' WHEN 'b' THEN 'INOUT' WHEN 'v' THEN 'VARIADIC' WHEN 't' THEN 'TABLE' ELSE 'IN' END) ORDER BY a.i)
 FROM unnest(coalesce(p.proallargtypes,p.proargtypes::oid[])) WITH ORDINALITY a(typ,i))
 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace JOIN pg_language l ON l.oid=p.prolang
 WHERE n.nspname=$1 AND p.proname=$2 AND p.oid<>ALL($3::oid[]) AND p.prokind='f'`
	f := &migrate.Function{Binding: d.Function.Binding, Comment: d.Function.Comment}
	var raw []byte
	if err := s.tx.QueryRowContext(ctx, read, d.Name.Schema, d.Name.Name, before).Scan(&f.Language, &d.SQL, &f.Return, &f.SetOf, &f.DefaultCount, &raw); err != nil {
		return err
	}
	var args []migrate.FunctionArg
	if raw != nil {
		if err := json.Unmarshal(raw, &args); err != nil {
			return err
		}
	}
	for _, a := range args {
		if a.Mode == "TABLE" {
			f.Table = append(f.Table, migrate.Column{Name: a.Name, Type: a.Type})
		} else {
			f.Args = append(f.Args, a)
		}
	}
	d.Function = f
	return nil
}

// Validate string bodies only after all overloads, tables and views exist.
// Otherwise a forward reference could bind to a different live overload.
func (s *shadowSchema) validateBodies(ctx context.Context, desired migrate.Schema) error {
	checking := false
	for _, d := range desired.Definitions {
		if d.CreateSQL == "" || d.Function == nil {
			continue
		}
		if !checking {
			if _, err := s.tx.ExecContext(ctx, "SET LOCAL check_function_bodies=on"); err != nil {
				return err
			}
			checking = true
		}
		if err := s.executeOne(ctx, createVerb(d.CreateSQL, false, true)); err != nil {
			return fmt.Errorf("%s: validate function %s: %w", d.Source, functionSignature(d), err)
		}
	}
	if checking {
		_, err := s.tx.ExecContext(ctx, "SET LOCAL check_function_bodies=off")
		return err
	}
	return nil
}

// Mark the declared objects, then let PostgreSQL resolve COMMENT targets.
// An untouched marker means no comment was specified, distinct from IS NULL.
func (s *shadowSchema) bindComments(ctx context.Context, desired migrate.Schema) error {
	for i, group := range slices.Clone(desired.Definitions) {
		d := &desired.Definitions[i]
		if len(group.Comments) == 0 {
			continue
		}
		if d.Trigger != nil {
			for _, c := range group.Comments {
				if err := s.executeOne(ctx, c.SQL); err != nil {
					return fmt.Errorf("%s: %w", c.Source, err)
				}
			}
			continue
		}
		d.Comments = nil
		for _, c := range group.Comments {
			if err := s.resolveComment(ctx, desired, d, c); err != nil {
				return fmt.Errorf("%s: COMMENT ON %s %s: %w", c.Source, d.Kind, d.Name.Name, err)
			}
		}
	}
	return nil
}

func (s *shadowSchema) resolveComment(ctx context.Context, desired migrate.Schema, group *migrate.Definition, c migrate.SQLComment) error {
	marker := rand.Text()
	targets := map[*migrate.Definition]string{}
	for i := range desired.Definitions {
		d := &desired.Definitions[i]
		if d.CreateSQL == "" || d.Name != group.Name || d.Kind != group.Kind {
			continue
		}
		target := atlasdriver.NameString(d.Name)
		if d.Function != nil {
			target = functionSignature(*d)
		}
		targets[d] = target
		if err := s.executeOne(ctx, "COMMENT ON "+d.Kind+" "+target+" IS "+pq.QuoteLiteral(marker)); err != nil {
			return err
		}
	}
	if err := s.executeOne(ctx, c.SQL); err != nil {
		return err
	}
	for d, target := range targets {
		query := `SELECT coalesce(obj_description($1::regclass,'pg_class'),'')`
		if d.Function != nil {
			query = `SELECT coalesce(obj_description($1::regprocedure,'pg_proc'),'')`
		}
		var comment string
		if err := s.tx.QueryRowContext(ctx, query, target).Scan(&comment); err != nil {
			return err
		}
		if comment == marker {
			continue
		}
		if d.Function != nil {
			d.Function.Comment = &comment
		} else {
			d.View.Comment = comment
		}
		d.Comments = append(d.Comments, c)
		return nil
	}
	return errors.New("target not declared in the definitions folder")
}

// A default or check can switch from a removed overload to a new one.
// The new overload has to exist before ALTER TABLE, not just before views.
func (s *shadowSchema) bindTableReaders(ctx context.Context, d *migrate.Definition) error {
	const query = `SELECT CASE WHEN a.oid IS NULL THEN 'check' ELSE 'column' END, c.relname, coalesce(att.attname,k.conname)
 FROM pg_depend p
 LEFT JOIN pg_attrdef a ON p.classid='pg_attrdef'::regclass AND a.oid=p.objid
 LEFT JOIN pg_attribute att ON att.attrelid=a.adrelid AND att.attnum=a.adnum
 LEFT JOIN pg_constraint k ON p.classid='pg_constraint'::regclass AND k.oid=p.objid AND k.contype='c'
 JOIN pg_class c ON c.oid=coalesce(a.adrelid,k.conrelid)
 JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE p.refclassid='pg_proc'::regclass AND p.refobjid=$1::regprocedure AND n.nspname=$2 ORDER BY 1,2,3`
	rows, err := s.tx.QueryContext(ctx, query, functionSignature(*d), d.Name.Schema)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var reader migrate.DefinitionKey
		if err := rows.Scan(&reader.Kind, &reader.Name, &reader.Member); err != nil {
			return err
		}
		d.Function.Binding.TableReaders = append(d.Function.Binding.TableReaders, reader)
	}
	return rows.Err()
}

// Views depend through their rewrite rules. SQL-standard function bodies
// and defaults have direct edges. String bodies retain bindFunctions' reads.
func (s *shadowSchema) bindReferences(ctx context.Context, desired migrate.Schema) error {
	var signatures []string
	for _, d := range desired.Definitions {
		if d.Function != nil {
			signatures = append(signatures, functionSignature(d))
		}
	}
	const refs = `WITH deps AS (
 SELECT DISTINCT refclassid,refobjid FROM pg_depend
 WHERE deptype='n' AND ((classid='pg_proc'::regclass AND objid=to_regprocedure($1)) OR
 (classid='pg_rewrite'::regclass AND objid IN (SELECT oid FROM pg_rewrite WHERE ev_class=to_regclass($2) AND rulename='_RETURN'))))
 SELECT (SELECT coalesce(json_agg(json_build_object('schema',n.nspname,'name',c.relname) ORDER BY n.nspname,c.relname),'[]') FROM deps JOIN pg_class c ON c.oid=refobjid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE refclassid='pg_class'::regclass AND c.oid IS DISTINCT FROM to_regclass($2)),
 ARRAY(SELECT sig FROM unnest($3::text[]) sig JOIN deps ON refobjid=sig::regprocedure WHERE refclassid='pg_proc'::regclass ORDER BY 1)`
	for i := range desired.Definitions {
		d := &desired.Definitions[i]
		if d.Function != nil && d.Function.Binding.Changed && len(desired.Tables) > 0 {
			if err := s.bindTableReaders(ctx, d); err != nil {
				return err
			}
		}
		if d.CreateSQL == "" || d.Trigger != nil {
			continue
		}
		var fn, view any
		if d.Function != nil {
			fn = functionSignature(*d)
		} else {
			view = atlasdriver.NameString(d.Name)
			d.Calls = nil
			d.Dependencies = nil
		}
		var raw []byte
		var calls pq.StringArray
		if err := s.tx.QueryRowContext(ctx, refs, fn, view, pq.Array(signatures)).Scan(&raw, &calls); err != nil {
			return err
		}
		var relations []migrate.Name
		if err := json.Unmarshal(raw, &relations); err != nil {
			return err
		}
		for _, n := range relations {
			if !slices.Contains(d.Dependencies, n) {
				d.Dependencies = append(d.Dependencies, n)
			}
		}
		d.Calls = append(d.Calls, calls...)
		slices.Sort(d.Calls)
		d.Calls = slices.Compact(d.Calls)
	}
	return nil
}
