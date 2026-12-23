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
	realm, views, err := EvalHCL(p, nil)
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
	if len(views.Definitions) != 0 {
		s.Definitions = append(s.Definitions, views.Definitions...)
		// Keep early validation for self-contained schemas. A star over an
		// external or partial relation needs the live catalog to expand it.
		known := map[migrate.Name]bool{}
		for _, t := range s.Tables {
			known[t.Name] = !t.Partial
		}
		for _, v := range views.Definitions {
			known[v.Name] = true
		}
		for _, v := range views.Definitions {
			for _, n := range v.Dependencies {
				if !known[n] {
					return s, nil
				}
			}
		}
		if _, err := pgview.FromSchema(realm.Schemas[0].Name, s, nil); err != nil {
			return migrate.Schema{}, err
		}
	}
	return s, nil
}

// EvalHCL consumes a bundle's parser. Keep view blocks out of Atlas's table
// evaluator and Native snapshot, which cannot round-trip them.
func EvalHCL(p *hclparse.Parser, input map[string]cty.Value) (*schema.Realm, migrate.Schema, error) {
	var blocks hclsyntax.Blocks
	var views migrate.Schema
	for _, path := range slices.Sorted(maps.Keys(p.Files())) {
		body := p.Files()[path].Body.(*hclsyntax.Body)
		body.Blocks = slices.DeleteFunc(body.Blocks, func(b *hclsyntax.Block) bool {
			if b.Type == "view" || b.Type == "materialized" {
				blocks = append(blocks, b)
				return true
			}
			return false
		})
	}
	realm := &schema.Realm{}
	if err := postgres.EvalHCL.Eval(p, realm, input); err != nil {
		return nil, views, fmt.Errorf("evaluate HCL schemas: %w", err)
	}
	seen := map[migrate.Name]bool{}
	for _, b := range blocks {
		d, err := decodeView(b, realm)
		if err != nil {
			return nil, views, fmt.Errorf("%s: view %q: %w", b.DefRange(), strings.Join(b.Labels, "."), err)
		}
		if seen[d.Name] {
			return nil, views, fmt.Errorf("%s: duplicate view %s.%s", b.DefRange(), d.Name.Schema, d.Name.Name)
		}
		seen[d.Name] = true
		views.Definitions = append(views.Definitions, d)
	}
	return realm, views, nil
}

type viewBlock struct {
	Schema  hcl.Expression `hcl:"schema"`
	As      string         `hcl:"as"`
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
	d.Kind, d.SQL = viewKind, strings.TrimSpace(v.As)
	if d.SQL == "" {
		return d, fmt.Errorf("as must contain a SELECT")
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
	if v.Depends != nil {
		refs, diag := hcl.ExprList(v.Depends.Expr)
		if diag.HasErrors() {
			return d, diag
		}
		for _, ref := range refs {
			kind, name := reference(ref)
			if kind != "table" && kind != "view" {
				return d, fmt.Errorf("depends_on expects table.name or view.name references")
			}
			d.Dependencies = append(d.Dependencies, migrate.Name{Schema: ns, Name: name})
		}
	}
	deps, err := pgview.Dependencies(ns, d.SQL, d.Dependencies)
	d.Dependencies = deps
	return d, err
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
