package postgres

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/internal/pgview"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	"github.com/lib/pq"
)

// PostgreSQL discards typmods in pg_proc. Let its type parser resolve both
// aliases and modifiers before matching overloads.
func bindFunctions(ctx context.Context, q engine.Querier, desired migrate.Schema) error {
	types := map[string]string{}
	functions := map[migrate.Name][]migrate.Definition{}
	seen := map[string]bool{}
	for i := range desired.Definitions {
		d := &desired.Definitions[i]
		if d.Function == nil {
			continue
		}
		f := *d.Function
		d.Function = &f
		d.Dependencies = slices.Clone(d.Dependencies)
		resolve := func(typ string) (string, error) {
			if oid, ok := types[typ]; ok && oid != "" {
				return oid, nil
			}
			var oid string
			if err := q.QueryRowContext(ctx, `SELECT COALESCE(to_regtype($1)::oid::text,'')`, typ).Scan(&oid); err != nil {
				return "", err
			}
			types[typ] = oid
			if oid != "" {
				return oid, nil
			}
			// A relation's composite type or an enum may only exist after this
			// plan runs. Keep a symbolic identity until the postcondition rebinds it.
			var parts pq.StringArray
			if err := q.QueryRowContext(ctx, `SELECT parse_ident($1)`, strings.TrimSpace(strings.TrimSuffix(typ, "[]"))).Scan(&parts); err != nil {
				return "", err
			}
			n := migrate.Name{Schema: d.Name.Schema, Name: parts[len(parts)-1]}
			if len(parts) == 2 {
				n.Schema = parts[0]
			}
			if !slices.ContainsFunc(desired.Tables, func(t migrate.Table) bool { return t.Name == n }) && !slices.ContainsFunc(desired.Definitions, func(x migrate.Definition) bool { return x.Name == n && (x.Kind == "enum" || x.View != nil) }) {
				return "", fmt.Errorf("unknown type %s", typ)
			}
			if !slices.Contains(d.Dependencies, n) {
				d.Dependencies = append(d.Dependencies, n)
			}
			if strings.HasSuffix(typ, "[]") {
				return atlasdriver.NameString(n) + "[]", nil
			}
			return atlasdriver.NameString(n), nil
		}
		if err := bindFunction(ctx, q, d, resolve, seen); err != nil {
			return fmt.Errorf("function %s: %w", functionSignature(*d), err)
		}
		functions[d.Name] = append(functions[d.Name], *d)
	}
	if len(functions) == 0 {
		return nil
	}
	for i := range desired.Definitions {
		d := &desired.Definitions[i]
		if d.View == nil && (d.Function == nil || d.Function.Language != "SQL") {
			continue
		}
		d.Calls = nil
		var lookupErr error
		pgview.SQLReferences(d.Name.Schema, d.SQL, desired.Tables, func(n migrate.Name) {
			if d.Function != nil && !slices.Contains(d.Dependencies, n) {
				d.Dependencies = append(d.Dependencies, n)
			}
		}, func(n migrate.Name, args []string) {
			if len(functions[n]) == 0 || lookupErr != nil {
				return
			}
			// An exact match wins over candidates requiring implicit casts.
			// For unknown expressions keep all possible prerequisites.
			if args != nil && !slices.Contains(args, "") {
				var key string
				var live bool
				lookupErr = q.QueryRowContext(ctx, `WITH args AS (
 SELECT array_to_string(ARRAY(SELECT coalesce(to_regtype(t)::oid::text,'?') FROM unnest($1::text[]) t),' ') AS ids
)
SELECT '('||ids||')', EXISTS(SELECT FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
 WHERE n.nspname=$2 AND p.proname=$3 AND p.proargtypes::text=ids) FROM args`, pq.Array(args), n.Schema, n.Name).Scan(&key, &live)
				for _, fn := range functions[n] {
					if fn.Function.Binding.Identity == key {
						d.Calls = append(d.Calls, functionSignature(fn))
						return
					}
				}
				if live { // An undeclared overload already matches exactly.
					return
				}
			}
			for _, fn := range functions[n] {
				arity := len(fn.Function.InputTypes())
				if args == nil || len(args) >= arity-defaultCount(fn.Function) && len(args) <= arity || slices.ContainsFunc(fn.Function.Args, func(a migrate.FunctionArg) bool { return a.Mode == "VARIADIC" }) {
					d.Calls = append(d.Calls, functionSignature(fn))
				}
			}
		})
		if lookupErr != nil {
			return lookupErr
		}
		slices.Sort(d.Calls)
		d.Calls = slices.Compact(d.Calls)
	}
	return nil
}

func defaultCount(f *migrate.Function) int {
	n := 0
	for _, a := range f.Args {
		if a.Default != "" {
			n++
		}
	}
	return n
}

const liveFunction = `SELECT p.oid, pg_get_userbyid(p.proowner), md5(p::text || coalesce(obj_description(p.oid,'pg_proc'),'')),
 p.prosrc, l.lanname, p.provolatile, p.proisstrict, p.prosecdef, p.proparallel, p.proconfig,
 p.prorettype::text, p.proretset, p.proargnames, p.proargmodes::text[], p.proallargtypes::text[],
 coalesce(obj_description(p.oid,'pg_proc'),''), p.pronargdefaults, coalesce(pg_get_expr(p.proargdefaults,0),''),
 EXISTS(SELECT FROM pg_depend WHERE classid='pg_proc'::regclass AND objid=p.oid AND deptype='e')
 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace JOIN pg_language l ON l.oid=p.prolang
 WHERE n.nspname=$1 AND p.proname=$2 AND p.proargtypes::text=$3 AND p.prokind='f'`

func bindFunction(ctx context.Context, q engine.Querier, d *migrate.Definition, resolve func(string) (string, error), seen map[string]bool) error {
	f := d.Function
	prior := f.Binding
	b := &migrate.FunctionBinding{Changed: true, SignatureChanged: true}
	f.Binding = b
	var inputs, all, names, modes, outputs []string
	args := slices.Clone(f.Args)
	for _, c := range f.Table {
		args = append(args, migrate.FunctionArg{Type: c.Type, Name: c.Name, Mode: "TABLE"})
	}
	for _, a := range args {
		oid, err := resolve(a.Type)
		if err != nil {
			return err
		}
		mode := strings.ToLower(cmp.Or(a.Mode, "IN")[:1])
		if a.Mode == "INOUT" {
			mode = "b"
		}
		all = append(all, oid)
		names = append(names, a.Name)
		modes = append(modes, mode)
		if mode != "o" && mode != "t" {
			inputs = append(inputs, oid)
		}
		if mode != "i" && mode != "v" {
			outputs = append(outputs, oid)
		}
	}
	result := ""
	if f.Return != "" || len(outputs) > 1 {
		oid, err := resolve(cmp.Or(f.Return, "record"))
		if err != nil {
			return err
		}
		result = oid
	} else if len(outputs) == 1 {
		result = outputs[0]
	}
	key := strings.Join(inputs, " ")
	b.Identity = "(" + key + ")"
	identity := atlasdriver.NameString(d.Name) + b.Identity
	if seen[identity] {
		return errors.New("duplicate overload after resolving argument types")
	}
	seen[identity] = true
	var oid int64
	var owner, body, lang, vol, parallel, ret, comment, oldDefaults string
	var strict, security, set, extension bool
	var config, oldNames, oldModes, oldTypes pq.StringArray
	var oldCount int
	err := q.QueryRowContext(ctx, liveFunction, d.Name.Schema, d.Name.Name, key).Scan(
		&oid, &owner, &b.Baseline, &body, &lang, &vol, &strict, &security, &parallel, &config,
		&ret, &set, &oldNames, &oldModes, &oldTypes, &comment, &oldCount, &oldDefaults, &extension)
	if errors.Is(err, sql.ErrNoRows) {
		if prior != nil && prior.Baseline != "" {
			return errors.New("removed since preview; plan again")
		}
		return nil
	}
	if err != nil {
		return err
	}
	if extension {
		return errors.New("owned by an extension; cannot manage this overload")
	}
	var defaults string
	count := defaultCount(f)
	if count > 0 {
		tmp := *d
		tmp.Name = migrate.Name{Schema: "pg_temp", Name: fmt.Sprintf("sqlglot_defaults_%d", oid)}
		if err := scratchDDL(ctx, q, functionSQL(tmp)); err != nil {
			return fmt.Errorf("normalize defaults: %w", err)
		}
		if err := q.QueryRowContext(ctx, `SELECT pg_get_expr(proargdefaults,0) FROM pg_proc
 WHERE pronamespace=pg_my_temp_schema() AND proname=$1 AND proargtypes::text=$2`, tmp.Name.Name, key).Scan(&defaults); err != nil {
			return err
		}
	}
	if oldModes == nil {
		for range inputs {
			oldModes = append(oldModes, "i")
		}
		oldTypes = inputs
	}
	if oldNames == nil {
		oldNames = make([]string, len(oldTypes))
	}
	rebuild := oldCount > count || ret != result || set != (f.SetOf || len(f.Table) > 0)
	b.SignatureChanged = rebuild || oldCount != count || !slices.Equal(oldTypes, all) || !slices.Equal(oldModes, modes) || !slices.Equal(oldNames, names)
	if b.SignatureChanged && !rebuild {
		oldIn, oldOut := argumentShape(oldNames, oldModes, oldTypes)
		in, out := argumentShape(names, modes, all)
		for i, name := range oldIn {
			if name != "" && name != in[i] {
				rebuild = true
			}
		}
		// A single OUT parameter is a scalar. Only a record's output
		// names and types constrain replacement in place.
		if (len(oldOut) > 1 || len(out) > 1) && !slices.Equal(oldOut, out) {
			rebuild = true
		}
	}
	settings := map[string]string{}
	for _, item := range config {
		k, v, _ := strings.Cut(item, "=")
		settings[strings.ToLower(k)] = v
	}
	want := map[string]string{}
	for k, vs := range f.Config {
		want[strings.ToLower(k)] = strings.Join(vs, ", ")
	}
	b.Changed = b.SignatureChanged || defaults != oldDefaults || body != d.SQL || !strings.EqualFold(lang, f.Language) ||
		vol != strings.ToLower(cmp.Or(f.Volatility, "VOLATILE")[:1]) || strict != (f.Strict != nil && *f.Strict) ||
		security != (f.Security == "DEFINER") || parallel != strings.ToLower(cmp.Or(f.Parallel, "UNSAFE")[:1]) ||
		!maps.Equal(settings, want) || f.Comment != nil && *f.Comment != comment
	if b.Changed && prior != nil && prior.Baseline != b.Baseline {
		return errors.New("changed since preview; plan again")
	}
	if !rebuild {
		return nil
	}
	var delegated bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_proc p, aclexplode(p.proacl) a WHERE p.oid=$1 AND a.grantor<>p.proowner)`, oid).Scan(&delegated); err != nil {
		return err
	}
	if delegated {
		return errors.New("cannot preserve the grantor of a delegated EXECUTE grant during rebuild")
	}
	if f.Comment == nil && comment != "" {
		f.Comment = &comment
	}
	target := "FUNCTION " + functionSignature(*d)
	restore, refusal, err := functionPrivileges(ctx, q, readerRef{oid: oid, schema: d.Name.Schema, name: d.Name.Name}, target, []string{"ALTER " + target + " OWNER TO " + atlasdriver.QuoteIdent(owner)})
	if err != nil {
		return err
	}
	if refusal != "" {
		return errors.New(refusal)
	}
	if prior != nil && !slices.Equal(prior.Restore, restore) {
		return errors.New("owner or grants changed since preview; plan again")
	}
	b.Restore = restore
	return nil
}

func argumentShape(names, modes, types []string) (inputs []string, outputs []migrate.FunctionArg) {
	for i, mode := range modes {
		if mode != "o" && mode != "t" {
			inputs = append(inputs, names[i])
		}
		if mode != "i" && mode != "v" {
			outputs = append(outputs, migrate.FunctionArg{Name: names[i], Type: types[i]})
		}
	}
	return
}
