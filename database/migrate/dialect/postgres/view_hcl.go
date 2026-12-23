package postgres

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"ariga.io/atlas/sql/postgres"
	"ariga.io/atlas/sql/schema"
	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/internal/pgview"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/sqlglot"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/gohcl"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

func readHCL(d *atlasdriver.Dialect, source string, partial map[string]bool) (migrate.Schema, error) {
	p := hclparse.NewParser()
	if _, diag := p.ParseHCL([]byte(source), atlasdriver.DesiredHCLFile); diag.HasErrors() {
		return migrate.Schema{}, diag
	}
	realm, declarations, err := EvalHCL(p, nil)
	if err != nil {
		return migrate.Schema{}, err
	}
	if len(realm.Schemas) != 1 {
		return migrate.Schema{}, fmt.Errorf("postgres: expected one schema, got %d", len(realm.Schemas))
	}
	s, err := d.SchemaFromAtlas(realm.Schemas[0])
	if err != nil {
		return migrate.Schema{}, err
	}
	s = atlasdriver.WithPartial(s, partial)
	s.Definitions = append(s.Definitions, declarations.Definitions...)
	var views []migrate.Definition
	for _, def := range declarations.Definitions {
		if def.View != nil && !hasTableFunctionStar(def.SQL) {
			views = append(views, def)
		}
	}
	if len(views) != 0 {
		// Keep early validation for self-contained schemas. A star over an
		// external or partial relation needs the live catalog to expand it.
		known := map[migrate.Name]bool{}
		for _, t := range s.Tables {
			known[t.Name] = !t.Partial
		}
		for _, v := range views {
			known[v.Name] = true
		}
		for _, v := range views {
			for _, n := range v.Dependencies {
				if !known[n] {
					return s, nil
				}
			}
		}
		if _, err := pgview.FromSchema(realm.Schemas[0].Name, migrate.Schema{Tables: s.Tables, Definitions: views}, nil); err != nil {
			return migrate.Schema{}, err
		}
	}
	return s, nil
}

// A star over a table function needs PostgreSQL's overload resolution. Omit
// that view only from early output validation, never from the rendered schema.
func hasTableFunctionStar(querySQL string) bool {
	if !strings.Contains(querySQL, "*") {
		return false
	}
	query, err := sqlglot.ParseOne(querySQL, "postgres")
	if err != nil || len(query.FindAll("Star")) == 0 {
		return false
	}
	for _, src := range query.FindAll("Table", "Lateral", "Unnest") {
		if src.Class == "Unnest" || (src.This() != nil && src.This().Class != "Identifier" && src.This().Class != "Subquery") {
			return true
		}
	}
	return false
}

// EvalHCL consumes a bundle's parser. Keep views and functions out of Atlas's table
// evaluator and Native snapshot, which cannot round-trip them.
func EvalHCL(p *hclparse.Parser, input map[string]cty.Value) (*schema.Realm, migrate.Schema, error) {
	var blocks hclsyntax.Blocks
	var declarations migrate.Schema
	for _, path := range slices.Sorted(maps.Keys(p.Files())) {
		body := p.Files()[path].Body.(*hclsyntax.Body)
		body.Blocks = slices.DeleteFunc(body.Blocks, func(b *hclsyntax.Block) bool {
			if b.Type == "view" || b.Type == "materialized" || b.Type == "function" {
				blocks = append(blocks, b)
				return true
			}
			return false
		})
	}
	realm := &schema.Realm{}
	if err := postgres.EvalHCL.Eval(p, realm, input); err != nil {
		return nil, declarations, fmt.Errorf("evaluate HCL schemas: %w", err)
	}
	views := map[migrate.Name]bool{}
	for _, b := range blocks {
		source := p.Files()[b.TypeRange.Filename].Bytes
		if attr := b.Body.Attributes["as"]; attr != nil && (b.Type == "function" || b.Type == "view") {
			return nil, declarations, fmt.Errorf(`%s: %s: use "body" instead of "as"`, attr.Range(), b.Type)
		}
		if attr := b.Body.Attributes["body"]; attr != nil {
			if err := validateSQLSource(attr.Expr, source); err != nil {
				return nil, declarations, fmt.Errorf("%s: body: %w", b.DefRange(), err)
			}
		}
		var d migrate.Definition
		var err error
		if b.Type == "function" {
			d, err = decodeFunction(b, realm, source)
		} else {
			d, err = decodeView(b, realm)
		}
		if err != nil {
			return nil, declarations, fmt.Errorf("%s: %s %q: %w", b.DefRange(), b.Type, strings.Join(b.Labels, "."), err)
		}
		if d.View != nil {
			if views[d.Name] {
				return nil, declarations, fmt.Errorf("%s: duplicate view %s", b.DefRange(), atlasdriver.NameString(d.Name))
			}
			views[d.Name] = true
		}
		declarations.Definitions = append(declarations.Definitions, d)
	}
	return realm, declarations, nil
}

type viewBlock struct {
	Schema  hcl.Expression `hcl:"schema"`
	Body    string         `hcl:"body"`
	Comment string         `hcl:"comment,optional"`
	Check   *hcl.Attribute `hcl:"check_option"`
	Depends *hcl.Attribute `hcl:"depends_on"`
	Columns []struct {
		Name string         `hcl:"name,label"`
		Type *hcl.Attribute `hcl:"type"`
		Null bool           `hcl:"null,optional"`
	} `hcl:"column,block"`
	Security *struct {
		Barrier bool `hcl:"barrier,optional"`
		Invoker bool `hcl:"invoker,optional"`
	} `hcl:"security,block"`
}

func decodeView(b *hclsyntax.Block, realm *schema.Realm) (migrate.Definition, error) {
	var d migrate.Definition
	if b.Type == "materialized" {
		return d, fmt.Errorf("materialized views are not supported")
	}
	if len(b.Labels) != 1 || strings.TrimSpace(b.Labels[0]) == "" {
		return d, fmt.Errorf("expected one non-empty view name")
	}
	var v viewBlock
	if diag := gohcl.DecodeBody(b.Body, nil, &v); diag.HasErrors() {
		return d, diag
	}
	kind, ns := reference(v.Schema)
	s, ok := realm.Schema(ns)
	if kind != "schema" || !ok {
		return d, fmt.Errorf("schema must reference a declared schema (e.g. schema.public)")
	}
	d.Name = migrate.Name{Schema: ns, Name: b.Labels[0]}
	if _, ok := s.Table(d.Name.Name); ok {
		return d, fmt.Errorf("name already used by a table")
	}
	d.Kind, d.SQL = viewKind, strings.TrimSpace(v.Body)
	if d.SQL == "" {
		return d, fmt.Errorf("body must contain a SELECT")
	}
	d.View = &migrate.View{Comment: v.Comment}
	if v.Check != nil {
		d.View.CheckOption = hcl.ExprAsKeyword(v.Check.Expr)
		if d.View.CheckOption != "LOCAL" && d.View.CheckOption != "CASCADED" {
			return d, fmt.Errorf("check_option must be LOCAL or CASCADED")
		}
	}
	if v.Security != nil {
		d.View.SecurityBarrier, d.View.SecurityInvoker = v.Security.Barrier, v.Security.Invoker
	}
	seen := map[string]bool{}
	for _, col := range v.Columns {
		if strings.TrimSpace(col.Name) == "" || seen[col.Name] {
			return d, fmt.Errorf("empty or duplicate column %q", col.Name)
		}
		seen[col.Name] = true
		typ, err := viewColumnType(col.Type)
		if err != nil {
			return d, fmt.Errorf("column %q: %w", col.Name, err)
		}
		d.View.Columns = append(d.View.Columns, migrate.Column{Name: col.Name, Type: typ, Nullable: col.Null})
	}
	deps, err := declaredDependencies(v.Depends, &d)
	if err != nil {
		return d, err
	}
	d.Dependencies, err = pgview.Dependencies(ns, d.SQL, deps)
	return d, err
}

func declaredDependencies(attr *hcl.Attribute, d *migrate.Definition) ([]migrate.Name, error) {
	var deps []migrate.Name
	if attr != nil {
		refs, diag := hcl.ExprList(attr.Expr)
		if diag.HasErrors() {
			return nil, diag
		}
		for _, ref := range refs {
			kind, name := reference(ref)
			if kind == "function" {
				d.DependsOnFunctions = append(d.DependsOnFunctions, migrate.Name{Schema: d.Name.Schema, Name: name})
				continue
			}
			if kind != "table" && kind != "view" {
				return nil, fmt.Errorf("depends_on expects table.name, view.name or function.name references")
			}
			deps = append(deps, migrate.Name{Schema: d.Name.Schema, Name: name})
		}
	}
	return deps, nil
}

func reference(expr hcl.Expression) (string, string) {
	t, diag := hcl.AbsTraversalForExpr(expr)
	if diag.HasErrors() || len(t) != 2 {
		return "", ""
	}
	if a, ok := t[1].(hcl.TraverseAttr); ok {
		return t.RootName(), a.Name
	}
	return "", ""
}

func viewColumnType(attr *hcl.Attribute) (string, error) {
	if attr == nil {
		return "", fmt.Errorf("type is required")
	}
	var name string
	if call, ok := attr.Expr.(*hclsyntax.FunctionCallExpr); ok && call.Name == "sql" && len(call.Args) == 1 {
		if diag := gohcl.DecodeExpression(call.Args[0], nil, &name); diag.HasErrors() {
			return "", diag
		}
	} else if keyword := hcl.ExprAsKeyword(attr.Expr); keyword != "" {
		for _, spec := range postgres.TypeRegistry.Specs() {
			if spec.Name == keyword {
				name = spec.T
				break
			}
		}
	}
	if strings.TrimSpace(name) == "" {
		return "", fmt.Errorf("expected a PostgreSQL type or sql(\"type\")")
	}
	t, err := postgres.ParseType(name)
	if err != nil {
		return "", err
	}
	return postgres.FormatType(t)
}
