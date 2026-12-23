package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

// PostgreSQL permits replacement only if every existing column retains its
// position, name, type, typmod and collation. Appending columns is fine.
type viewColumn struct {
	Name, Type string
	Collation  uint32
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
 (SELECT json_agg(json_build_object('name',attname,'type',format_type(atttypid,atttypmod),'collation',attcollation::int) ORDER BY attnum)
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

func bindQuery(ctx context.Context, tx engine.Querier, d *migrate.Definition, shadow map[migrate.Name]bool) (storedView, error) {
	name := atlasdriver.QuoteIdent(d.Name.Name)
	body, err := shadowSQL(d.SQL, shadow)
	if err != nil {
		return storedView{}, err
	}
	if err = scratchDDL(ctx, tx, "CREATE TEMP VIEW "+name+viewHeader(d.View)+bodyMarker+body); err != nil {
		return storedView{}, err
	}
	shadow[d.Name] = true
	want, err := readView(ctx, tx, "pg_temp."+name)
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

// Bind the actual SELECT, never run it. Temporary objects shadow only the
// planned relations. PostgreSQL resolves external tables, overloaded functions,
// casts and stars, and prints both sides in the same search path.
func bindViews(ctx context.Context, q engine.Querier, current, desired migrate.Schema, tables engine.Diff) (migrate.Schema, error) {
	desired.Definitions = slices.Clone(desired.Definitions)
	declared := map[migrate.Name]*migrate.Definition{}
	live := map[migrate.Name]storedView{}
	reviewed := map[migrate.Name]*migrate.ViewBinding{}
	for i := range desired.Definitions {
		d := &desired.Definitions[i]
		if d.View == nil {
			continue
		}
		v := *d.View
		reviewed[d.Name] = v.Binding
		d.View = &v
		declared[d.Name] = d
	}
	err := withScratch(ctx, q, func(tx engine.Querier) error {
		for name := range declared {
			old, err := readView(ctx, tx, atlasdriver.NameString(name))
			if err != nil {
				return err
			}
			live[name] = old
		}
		shadow := map[migrate.Name]bool{}
		roots, err := prepareTables(ctx, tx, current, desired, tables, shadow)
		if err != nil {
			return err
		}
		visiting := map[migrate.Name]bool{}
		var bind func(migrate.Name) error
		bind = func(n migrate.Name) error {
			d := declared[n]
			if d == nil || shadow[n] {
				return nil
			}
			if visiting[n] {
				return fmt.Errorf("cyclic view dependency at %s", atlasdriver.NameString(n))
			}
			visiting[n] = true
			for _, dep := range d.Dependencies {
				if err := bind(dep); err != nil {
					return err
				}
			}
			want, err := bindQuery(ctx, tx, d, shadow)
			if err != nil {
				return fmt.Errorf("view %s: %w", atlasdriver.NameString(n), err)
			}
			old := live[n]
			if d.View.Comment == "" {
				d.View.Comment = old.comment
			}
			changed := old.body != want.body || old.options != want.options || old.comment != d.View.Comment || !slices.Equal(old.columns, want.columns)
			if old.body != "" && (len(old.columns) > len(want.columns) || !slices.Equal(old.columns, want.columns[:len(old.columns)])) {
				roots = append(roots, engine.ColumnRef{Table: n})
			}
			d.View.Binding = &migrate.ViewBinding{Changed: changed, Baseline: old.fingerprint()}
			return nil
		}
		for _, d := range desired.Definitions {
			if err := bind(d.Name); err != nil {
				return err
			}
		}
		return withEmptySearchPath(ctx, tx, func(tx engine.Querier) error {
			var found foundReaders
			var err error
			if len(roots) > 0 {
				found, err = findReaders(ctx, tx, roots)
				if err != nil {
					return err
				}
			}
			for n, d := range declared {
				if err := bindRebuild(ctx, tx, n, d.View.Binding, live[n], reviewed[n], roots, found); err != nil {
					return err
				}
			}
			return checkReaders(ctx, tx, found, shadow)
		})
	})
	return desired, err
}

func bindRebuild(ctx context.Context, tx engine.Querier, n migrate.Name, b *migrate.ViewBinding, live storedView, prior *migrate.ViewBinding, roots []engine.ColumnRef, found foundReaders) error {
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
	restore, err := viewAttachments(ctx, tx, readerRef{schema: n.Schema, name: n.Name, kind: "v"}, []string{owner})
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

func prepareTables(ctx context.Context, tx engine.Querier, current, desired migrate.Schema, tables engine.Diff, shadow map[migrate.Name]bool) ([]engine.ColumnRef, error) {
	changes := tables.Changes()
	// Use Atlas's exact enum labels and schema qualification. The scratch
	// transaction rolls the types back along with the tables that use them.
	var enums []string
	for _, c := range changes {
		if c.Kind == "enum" && c.Action == "add" {
			enums = append(enums, c.ID)
		}
	}
	ops, err := tables.Lower(enums, nil)
	if err != nil {
		return nil, err
	}
	for _, op := range ops {
		for _, stmt := range op.Statements {
			if err := scratchDDL(ctx, tx, stmt.SQL); err != nil {
				return nil, fmt.Errorf("prepare enum %s: %w", atlasdriver.NameString(op.Object), err)
			}
		}
	}
	partial := map[migrate.Name]bool{}
	for _, t := range desired.Tables {
		partial[t.Name] = t.Partial
		if !slices.ContainsFunc(changes, func(c migrate.Change) bool {
			return c.Object == t.Name && (c.Kind == "table" || c.Kind == "column" && (!t.Partial || c.Action != "drop"))
		}) {
			continue
		}
		if err := shadowTable(ctx, tx, current, t); err != nil {
			return nil, fmt.Errorf("prepare columns of %s: %w", atlasdriver.NameString(t.Name), err)
		}
		shadow[t.Name] = true
	}
	var roots []engine.ColumnRef
	for _, f := range tables.Forcing() {
		for _, col := range f.Columns {
			if partial[col.Table] && col.Dropped != "" {
				continue
			}
			if col.Dropped == engine.DroppedTable && col.Column == "" {
				for _, d := range desired.Definitions {
					if slices.Contains(d.Dependencies, col.Table) {
						return nil, fmt.Errorf("view %s reads table %s which the plan drops", atlasdriver.NameString(d.Name), atlasdriver.NameString(col.Table))
					}
				}
			}
			roots = append(roots, col)
		}
	}
	return roots, nil
}

// Keep surviving columns in physical order and append new ones, as ALTER
// TABLE does. Do not copy defaults, constraints or data into the scratch table.
func shadowTable(ctx context.Context, q engine.Querier, current migrate.Schema, t migrate.Table) error {
	var columns []string
	seen := map[string]bool{}
	add := func(c migrate.Column) {
		columns = append(columns, atlasdriver.QuoteIdent(c.Name)+" "+c.Type)
		seen[c.Name] = true
	}
	for _, old := range current.Tables {
		if old.Name != t.Name {
			continue
		}
		for _, c := range old.Columns {
			if i := slices.IndexFunc(t.Columns, func(next migrate.Column) bool { return next.Name == c.Name }); i >= 0 {
				add(t.Columns[i])
			} else if t.Partial {
				add(c)
			}
		}
	}
	for _, c := range t.Columns {
		if !seen[c.Name] {
			add(c)
		}
	}
	return scratchDDL(ctx, q, "CREATE TEMP TABLE "+atlasdriver.QuoteIdent(t.Name.Name)+" ("+strings.Join(columns, ", ")+")")
}
