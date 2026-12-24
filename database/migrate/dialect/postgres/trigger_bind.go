package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	"github.com/lib/pq"
)

func triggerTarget(d migrate.Definition) string {
	return atlasdriver.QuoteIdent(d.Trigger.Name) + " ON " + atlasdriver.NameString(d.Name)
}

type storedTrigger struct {
	definition, comment, enabled, baseline string
	constraint                             bool
	columns, calls                         pq.StringArray
}

// Read the old edges too: a rewritten trigger can stop using a column or
// function that will disappear. Only declared trigger OIDs may be ignored by
// the function rebuild guard.
func readTriggers(ctx context.Context, q engine.Querier, desired migrate.Schema) (map[int]storedTrigger, []int64, error) {
	var signatures []string
	for _, d := range desired.Definitions {
		if d.Function != nil {
			signatures = append(signatures, functionSignature(d))
		}
	}
	const query = `SELECT t.oid, pg_get_triggerdef(t.oid), t.tgconstraint<>0, t.tgenabled,
 coalesce(obj_description(t.oid,'pg_trigger'),''), md5(t::text || coalesce(obj_description(t.oid,'pg_trigger'),'')),
 ARRAY(SELECT a.attname FROM pg_depend p JOIN pg_attribute a ON a.attrelid=p.refobjid AND a.attnum=p.refobjsubid
 WHERE p.classid='pg_trigger'::regclass AND p.objid=t.oid AND p.refclassid='pg_class'::regclass AND p.refobjid=t.tgrelid),
 ARRAY(SELECT sig FROM unnest($3::text[]) sig JOIN pg_depend p ON p.refobjid=to_regprocedure(sig)
 WHERE p.classid='pg_trigger'::regclass AND p.objid=t.oid AND p.refclassid='pg_proc'::regclass ORDER BY sig)
 FROM pg_trigger t WHERE t.tgrelid=to_regclass($1) AND t.tgname=$2 AND NOT t.tgisinternal`
	triggers := map[int]storedTrigger{}
	var ids []int64
	for i, d := range desired.Definitions {
		if d.Trigger == nil {
			continue
		}
		var t storedTrigger
		var oid int64
		err := q.QueryRowContext(ctx, query, atlasdriver.NameString(d.Name), d.Trigger.Name, pq.Array(signatures)).Scan(&oid, &t.definition, &t.constraint, &t.enabled, &t.comment, &t.baseline, &t.columns, &t.calls)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s: read trigger %s: %w", d.Source, triggerTarget(d), err)
		}
		triggers[i] = t
		ids = append(ids, oid)
	}
	return triggers, ids, nil
}

func (s *shadowSchema) bindTriggers(ctx context.Context, desired migrate.Schema, tables engine.Diff, live map[int]storedTrigger) error {
	shadow, _, err := readTriggers(ctx, s.tx, desired)
	if err != nil {
		return err
	}
	for i := range desired.Definitions {
		d := &desired.Definitions[i]
		if d.Trigger == nil {
			continue
		}
		old, want := live[i], shadow[i]
		if want.definition == "" {
			return fmt.Errorf("%s: trigger %s not found in shadow", d.Source, triggerTarget(*d))
		}
		d.SQL, d.Calls = want.definition, want.calls
		b := &migrate.TriggerBinding{Baseline: old.baseline}
		changed := old.definition != want.definition
		if old.definition != "" {
			b.Rebuild = changed && (old.constraint || want.constraint)
			for _, f := range tables.Forcing() {
				for _, col := range f.Columns {
					if col.Table != d.Name || col.Dropped == engine.DroppedTable {
						continue
					}
					if col.Dropped == engine.DroppedColumn && slices.ContainsFunc(desired.Tables, func(t migrate.Table) bool { return t.Name == d.Name && t.Partial }) {
						continue
					}
					if slices.Contains(old.columns, col.Column) {
						b.Rebuild = true
					}
				}
			}
			for _, other := range desired.Definitions {
				if other.View != nil && other.Name == d.Name && len(other.View.Binding.Restore) > 0 ||
					other.Function != nil && len(other.Function.Binding.Restore) > 0 && slices.Contains(old.calls, functionSignature(other)) {
					b.Rebuild = true
				}
			}
		}
		add := func(sql, source string) {
			b.Statements = append(b.Statements, migrate.DefinitionStatement{SQL: sql, Source: source})
		}
		if changed || b.Rebuild {
			replace := !b.Rebuild && old.definition != ""
			add(createVerb(d.CreateSQL, !replace, replace), d.Source)
			// CREATE OR REPLACE also resets tgenabled to origin.
			if old.definition != "" && old.enabled != "O" {
				mode := map[string]string{"D": "DISABLE", "A": "ENABLE ALWAYS", "R": "ENABLE REPLICA"}[old.enabled]
				add("ALTER TABLE "+atlasdriver.NameString(d.Name)+" "+mode+" TRIGGER "+atlasdriver.QuoteIdent(d.Trigger.Name), d.Source)
			}
		}
		source := d.Source
		if len(d.Comments) == 0 {
			want.comment = old.comment
		} else {
			source = d.Comments[len(d.Comments)-1].Source
		}
		if b.Rebuild {
			old.comment = ""
		}
		if old.comment != want.comment {
			value := "NULL"
			if want.comment != "" {
				value = pq.QuoteLiteral(want.comment)
			}
			add("COMMENT ON TRIGGER "+triggerTarget(*d)+" IS "+value, source)
		}
		if prior := d.Trigger.Binding; prior != nil && len(b.Statements) > 0 && prior.Baseline != b.Baseline {
			return fmt.Errorf("%s: trigger %s changed since preview; plan again", d.Source, triggerTarget(*d))
		}
		d.Trigger = &migrate.Trigger{Name: d.Trigger.Name, Binding: b}
	}
	return nil
}
