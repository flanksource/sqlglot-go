package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

// PostgreSQL permits replacement only if every existing column retains its
// position, name, type, typmod and collation. Appending columns is fine.
type viewColumn struct {
	Name, Type string
	Collation  string
}

type storedView struct {
	body, options, comment, owner string
	columns                       []viewColumn
}

func readView(ctx context.Context, q engine.Querier, name string) (storedView, error) {
	var v storedView
	var kind string
	var columns []byte
	err := q.QueryRowContext(ctx, `SELECT c.relkind, pg_get_viewdef(c.oid,false),
 COALESCE((SELECT string_agg(opt, ',' ORDER BY opt) FROM unnest(c.reloptions) opt),''),
 COALESCE(obj_description(c.oid,'pg_class'),''), pg_get_userbyid(c.relowner),
 (SELECT json_agg(json_build_object('name',attname,'type',format_type(atttypid,atttypmod),'collation',attcollation::regcollation::text) ORDER BY attnum)
 FROM pg_attribute WHERE attrelid=c.oid AND attnum>0 AND NOT attisdropped)
 FROM pg_class c WHERE c.oid=to_regclass($1)`, name).Scan(&kind, &v.body, &v.options, &v.comment, &v.owner, &columns)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil
	}
	if kind != "" && kind != "v" {
		return v, fmt.Errorf("%s is not an ordinary view", name)
	}
	if err != nil {
		return v, err
	}
	err = json.Unmarshal(columns, &v.columns)
	return v, err
}

func (v storedView) fingerprint() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q %q %q %#v", v.body, v.options, v.comment, v.columns))))
}

func (s *shadowSchema) bindViews(ctx context.Context, desired migrate.Schema, tables engine.Diff) error {
	var roots []engine.ColumnRef
	for _, f := range tables.Forcing() {
		for _, col := range f.Columns {
			if col.Dropped != "" && slices.ContainsFunc(desired.Tables, func(t migrate.Table) bool { return t.Name == col.Table && t.Partial }) {
				continue
			}
			if col.Dropped == engine.DroppedTable && col.Column == "" {
				for _, d := range desired.Definitions {
					if d.Trigger == nil && slices.Contains(d.Dependencies, col.Table) {
						return fmt.Errorf("view %s reads table %s which the plan drops", atlasdriver.NameString(d.Name), atlasdriver.NameString(col.Table))
					}
				}
			}
			roots = append(roots, col)
		}
	}
	live := map[migrate.Name]storedView{}
	prior := map[migrate.Name]*migrate.ViewBinding{}
	for i := range desired.Definitions {
		d := &desired.Definitions[i]
		if d.Function != nil && len(d.Function.Binding.Restore) > 0 {
			roots = append(roots, engine.ColumnRef{Table: d.Name, Function: d.Function.Binding.Identity})
		}
		if d.View == nil {
			continue
		}
		v := *d.View
		d.View = &v
		prior[d.Name] = v.Binding
		old, err := readView(ctx, s.live, atlasdriver.NameString(d.Name))
		if err != nil {
			return err
		}
		live[d.Name] = old
		want, err := bindQuery(ctx, s.tx, d)
		if err != nil {
			return fmt.Errorf("view %s: %w", atlasdriver.NameString(d.Name), err)
		}
		if v.Comment == "" && len(d.Comments) == 0 {
			v.Comment = old.comment
		}
		changed, rebuild := compareView(old, want, v.Comment)
		if rebuild {
			roots = append(roots, engine.ColumnRef{Table: d.Name})
		}
		v.Binding = &migrate.ViewBinding{Changed: changed, Baseline: old.fingerprint()}
	}
	return withEmptySearchPath(ctx, s.live, func(q engine.Querier) error {
		var found foundReaders
		if len(roots) > 0 {
			var err error
			found, err = findReaders(ctx, q, roots)
			if err != nil {
				return err
			}
		}
		triggers := map[migrate.Name][]string{}
		for _, d := range desired.Definitions {
			if d.Trigger != nil {
				triggers[d.Name] = append(triggers[d.Name], d.Trigger.Name)
			} else if d.Drop != nil && d.Kind == "trigger" {
				triggers[d.Name] = append(triggers[d.Name], d.Drop.Member)
			}
		}
		for _, d := range desired.Definitions {
			if d.View != nil {
				if err := bindRebuild(ctx, q, d.Name, d.View.Binding, live[d.Name], prior[d.Name], roots, found, triggers[d.Name]); err != nil {
					return err
				}
			}
		}
		if len(found.refs) == 0 {
			return nil
		}
		// Recompile external readers against the new outputs, including readers
		// of functions whose return type changes. Never execute their queries.
		for _, r := range found.refs {
			if slices.ContainsFunc(desired.Definitions, func(d migrate.Definition) bool {
				return d.Drop != nil && d.Name.Schema == r.schema && (r.kind == "v" && d.Kind == "view" && d.Name.Name == r.name || r.kind == "f" && d.Kind == "function" && d.Name.Name+d.Drop.Member == r.identity)
			}) {
				continue
			}
			if r.kind == "f" {
				s.functions = append(s.functions, r.oid)
			} else {
				s.relations = append(s.relations, r.oid)
			}
		}
		return s.copyDependencies(ctx, q, nil)
	})
}

func bindQuery(ctx context.Context, tx engine.Querier, d *migrate.Definition) (storedView, error) {
	want, err := readView(ctx, tx, atlasdriver.NameString(d.Name))
	if err != nil || len(d.View.Columns) == 0 {
		return want, err
	}
	if len(d.View.Columns) != len(want.columns) {
		return want, fmt.Errorf("declared %d columns but SELECT returns %d", len(d.View.Columns), len(want.columns))
	}
	for i, c := range d.View.Columns {
		if c.Type != want.columns[i].Type {
			return want, fmt.Errorf("column %s: declared %s but SELECT returns %s", c.Name, c.Type, want.columns[i].Type)
		}
	}
	return want, nil
}

func compareView(old, want storedView, comment string) (changed, rebuild bool) {
	changed = old.body != want.body || old.options != want.options || old.comment != comment || !slices.Equal(old.columns, want.columns)
	rebuild = old.body != "" && (len(old.columns) > len(want.columns) || !slices.Equal(old.columns, want.columns[:len(old.columns)]))
	return
}

func bindRebuild(ctx context.Context, tx engine.Querier, n migrate.Name, b *migrate.ViewBinding, live storedView, prior *migrate.ViewBinding, roots []engine.ColumnRef, found foundReaders, triggers []string) error {
	for _, col := range found.on[n] {
		if !slices.Contains(b.Before, col.Table) {
			b.Before = append(b.Before, col.Table)
		}
	}
	rebuild := len(b.Before) != 0 || slices.Contains(roots, engine.ColumnRef{Table: n})
	if prior != nil && (b.Changed || rebuild) && prior.Baseline != b.Baseline {
		return fmt.Errorf("view %s changed since preview; plan again", atlasdriver.NameString(n))
	}
	if !rebuild && (prior == nil || len(prior.Restore) == 0) {
		return nil
	}
	owner := "ALTER VIEW " + atlasdriver.NameString(n) + " OWNER TO " + atlasdriver.QuoteIdent(live.owner)
	restore, err := viewAttachments(ctx, tx, readerRef{schema: n.Schema, name: n.Name, kind: "v"}, []string{owner}, triggers)
	if err != nil {
		return err
	}
	if prior != nil && !slices.Equal(prior.Restore, restore) {
		return fmt.Errorf("view %s owner, grants or attachments differ from preview", atlasdriver.NameString(n))
	}
	if rebuild {
		b.Changed, b.Restore = true, restore
		// Two readers forced by the same column can also read each
		// other in a different order than the new declarations.
		for _, dep := range found.reads[n] {
			if len(found.on[dep]) > 0 && !slices.Contains(b.Before, dep) {
				b.Before = append(b.Before, dep)
			}
		}
	}
	return nil
}
