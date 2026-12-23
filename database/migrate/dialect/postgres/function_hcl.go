package postgres

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/sqlglot"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/gohcl"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/lib/pq"
	"github.com/zclconf/go-cty/cty"
	"golang.org/x/text/unicode/norm"
)

type functionBlock struct {
	Schema     hcl.Expression `hcl:"schema"`
	Lang       hcl.Expression `hcl:"lang"`
	As         hcl.Expression `hcl:"as"`
	Comment    *hcl.Attribute `hcl:"comment"`
	Strict     *hcl.Attribute `hcl:"strict"`
	Volatility *hcl.Attribute `hcl:"volatility"`
	Security   *hcl.Attribute `hcl:"security"`
	Parallel   *hcl.Attribute `hcl:"parallel"`
	Depends    *hcl.Attribute `hcl:"depends_on"`
	Return     *hcl.Attribute `hcl:"return"`
	Set        *hcl.Attribute `hcl:"return_set"`
	Table      *struct {
		Columns []struct {
			Name string         `hcl:"name,label"`
			Type hcl.Expression `hcl:"type"`
		} `hcl:"column,block"`
	} `hcl:"return_table,block"`
	Args []struct {
		Name    string         `hcl:"name,label"`
		Type    hcl.Expression `hcl:"type"`
		Mode    *hcl.Attribute `hcl:"mode"`
		Default *hcl.Attribute `hcl:"default"`
	} `hcl:"arg,block"`
	Config *struct {
		Params hcl.Body `hcl:",remain"`
	} `hcl:"config_params,block"`
}

// cty normalizes strings before Expr.Value. Decode quoted HCL escapes first
// so a combining character written as \u0301 is checked just like raw text.
func validateSQLSource(expr hcl.Expression, source []byte) error {
	r := expr.Range()
	raw := r.SliceBytes(source)
	if !norm.NFC.IsNormal(raw) {
		return fmt.Errorf("SQL must use NFC Unicode normalization")
	}
	if bytes.Contains(raw, []byte(`\u`)) || bytes.Contains(raw, []byte(`\U`)) {
		tokens, diags := hclsyntax.LexExpression(raw, r.Filename, r.Start)
		if diags.HasErrors() {
			return diags
		}
		for _, tok := range tokens {
			if tok.Type != hclsyntax.TokenQuotedLit {
				continue
			}
			literal, diags := hclsyntax.ParseStringLiteralToken(tok)
			if diags.HasErrors() {
				return diags
			}
			if !norm.NFC.IsNormalString(literal) {
				return fmt.Errorf("SQL must use NFC Unicode normalization")
			}
		}
	}
	return nil
}

func decodeFunction(b *hclsyntax.Block, source []byte) (migrate.Definition, error) {
	var d migrate.Definition
	if len(b.Labels) != 1 || !validName(b.Labels[0]) {
		return d, fmt.Errorf("expected one non-empty function name of at most 63 bytes")
	}
	// gohcl requires a fixed label count. PostgreSQL allows unnamed arguments.
	for _, arg := range b.Body.Blocks {
		if arg.Type == "arg" && len(arg.Labels) == 0 {
			arg.Labels = []string{""}
			arg.LabelRanges = []hcl.Range{arg.TypeRange}
		} else if arg.Type == "arg" && !validName(arg.Labels[0]) {
			return d, fmt.Errorf("invalid argument name %q", arg.Labels[0])
		}
	}
	var block functionBlock
	if diag := gohcl.DecodeBody(b.Body, nil, &block); diag.HasErrors() {
		return d, diag
	}
	kind, ns := reference(block.Schema)
	if kind != "schema" || !validName(ns) {
		return d, fmt.Errorf("schema must reference a declared schema (e.g. schema.public)")
	}
	// A dollar-quoted JSON object looks like an HCL template escape.
	// Ordinary $${name} and %%{ escapes are intentional and valid.
	if _, rest, ok := bytes.Cut(block.As.Range().SliceBytes(source), []byte("$${")); ok && bytes.Contains(rest, []byte("}$$")) {
		return d, fmt.Errorf("HCL rewrites $${ in as; separate the dollar quote from the opening brace, e.g. $j$ { ... } $j$")
	}
	body, err := stringValue(block.As)
	if err != nil || strings.TrimSpace(body) == "" {
		return d, fmt.Errorf("as must contain a non-empty function body string without NUL bytes")
	}
	f := &migrate.Function{Language: hcl.ExprAsKeyword(block.Lang)}
	if f.Language != "SQL" && f.Language != "PLpgSQL" {
		return d, fmt.Errorf("lang must be SQL or PLpgSQL")
	}
	if block.Comment != nil {
		comment, err := stringValue(block.Comment.Expr)
		if err != nil {
			return d, fmt.Errorf("comment: %w", err)
		}
		f.Comment = &comment
	}
	if block.Strict != nil {
		v, diag := block.Strict.Expr.Value(nil)
		if diag.HasErrors() || v.IsNull() || v.Type() != cty.Bool {
			return d, fmt.Errorf("strict must be a boolean")
		}
		strict := v.True()
		f.Strict = &strict
	}
	d = migrate.Definition{Name: migrate.Name{Schema: ns, Name: b.Labels[0]}, Kind: "function", SQL: body, Function: f}
	if f.Volatility, err = keyword(block.Volatility, "VOLATILE", "STABLE", "IMMUTABLE"); err != nil {
		return d, err
	}
	if f.Security, err = keyword(block.Security, "INVOKER", "DEFINER"); err != nil {
		return d, err
	}
	if f.Parallel, err = keyword(block.Parallel, "UNSAFE", "RESTRICTED", "SAFE"); err != nil {
		return d, err
	}
	if d.Dependencies, err = declaredDependencies(block.Depends, ns); err != nil {
		return d, err
	}
	if err := block.signature(f, source); err != nil {
		return d, err
	}
	if block.Config != nil {
		f.Config, err = configParams(block.Config.Params)
	}
	return d, err
}

func validName(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 63 && !strings.ContainsRune(s, 0)
}

func keyword(attr *hcl.Attribute, choices ...string) (string, error) {
	if attr == nil {
		return "", nil
	}
	v := hcl.ExprAsKeyword(attr.Expr)
	if !slices.Contains(choices, v) {
		return "", fmt.Errorf("%s must be one of %s", attr.Name, strings.Join(choices, ", "))
	}
	return v, nil
}

func (b *functionBlock) signature(f *migrate.Function, source []byte) error {
	inputs, results := map[string]bool{}, map[string]bool{}
	// PL/pgSQL puts all parameters in one namespace. SQL allows an input
	// and an output to share a name, but INOUT occupies both namespaces.
	if f.Language == "PLpgSQL" {
		results = inputs
	}
	var variadic, defaults bool
	var outputs []string
	for i, arg := range b.Args {
		mode, err := keyword(arg.Mode, "IN", "OUT", "INOUT", "VARIADIC")
		if err != nil {
			return err
		}
		input, output := mode != "OUT", mode == "OUT" || mode == "INOUT"
		if arg.Name != "" && (input && inputs[arg.Name] || output && results[arg.Name]) {
			return fmt.Errorf("duplicate argument %q", arg.Name)
		}
		typ, err := functionType(arg.Type)
		if err != nil {
			return fmt.Errorf("arg %d: %w", i+1, err)
		}
		a := migrate.FunctionArg{Name: arg.Name, Mode: mode, Type: typ}
		if output {
			results[arg.Name] = true
			outputs = append(outputs, identityType(typ))
		}
		if !input {
			if arg.Default != nil {
				return fmt.Errorf("OUT argument cannot have a default")
			}
		} else {
			inputs[arg.Name] = true
			if variadic {
				return fmt.Errorf("VARIADIC must be the last input argument")
			}
			variadic = mode == "VARIADIC"
			if variadic && !strings.HasSuffix(typ, "[]") {
				if name := identityType(typ); name != "anyarray" && name != "anycompatiblearray" {
					return fmt.Errorf("VARIADIC requires an array type")
				}
			}
			if arg.Default != nil {
				defaults = true
				if err := validateSQLSource(arg.Default.Expr, source); err != nil {
					return fmt.Errorf("arg %d default: %w", i+1, err)
				}
				a.Default, err = defaultSQL(arg.Default.Expr)
				if err != nil {
					return fmt.Errorf("arg %d default: %w", i+1, err)
				}
			} else if defaults {
				return fmt.Errorf("all input arguments after a default need defaults")
			}
		}
		f.Args = append(f.Args, a)
	}
	if b.Return != nil && b.Set != nil || b.Table != nil && (b.Return != nil || b.Set != nil) {
		return fmt.Errorf("return, return_set and return_table are mutually exclusive")
	}
	if b.Table != nil {
		if len(outputs) > 0 {
			return fmt.Errorf("return_table cannot be combined with OUT or INOUT")
		}
		if len(b.Table.Columns) == 0 {
			return fmt.Errorf("return_table requires columns")
		}
		for _, col := range b.Table.Columns {
			if !validName(col.Name) || results[col.Name] {
				return fmt.Errorf("invalid or duplicate output name %q", col.Name)
			}
			results[col.Name] = true
			typ, err := functionType(col.Type)
			if err != nil {
				return fmt.Errorf("column %q: %w", col.Name, err)
			}
			f.Table = append(f.Table, migrate.Column{Name: col.Name, Type: typ})
		}
		return nil
	}
	result := b.Return
	if b.Set != nil {
		result, f.SetOf = b.Set, true
	}
	if result == nil {
		if len(outputs) == 0 {
			return fmt.Errorf("expected return, return_set, return_table or OUT/INOUT arguments")
		}
		return nil
	}
	typ, err := functionType(result.Expr)
	if err != nil {
		return fmt.Errorf("%s: %w", result.Name, err)
	}
	if len(outputs) == 1 && identityType(typ) != outputs[0] || len(outputs) > 1 && identityType(typ) != "record" {
		return fmt.Errorf("return type conflicts with OUT/INOUT arguments")
	}
	f.Return = typ
	return nil
}

var paramName = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

func configParams(body hcl.Body) (map[string][]string, error) {
	attrs, diag := body.JustAttributes()
	if diag.HasErrors() {
		return nil, diag
	}
	config := make(map[string][]string, len(attrs))
	for name, attr := range attrs {
		v, err := stringValue(attr.Expr)
		if !paramName.MatchString(name) || err != nil {
			return nil, fmt.Errorf("config_params: expected a lower-case setting name and string value for %q", name)
		}
		values := []string{v}
		if (name == "search_path" || name == "temp_tablespaces") && v != "" {
			values = strings.Split(v, ",")
			for i, item := range values {
				values[i] = strings.TrimSpace(item)
				if !validName(values[i]) || strings.Contains(values[i], `"`) {
					return nil, fmt.Errorf("invalid %s entry %q", name, item)
				}
			}
		}
		config[name] = values
	}
	return config, nil
}

func defaultSQL(expr hcl.Expression) (string, error) {
	if call, ok := expr.(*hclsyntax.FunctionCallExpr); ok && call.Name == "sql" {
		sql, err := rawSQL(call)
		if err != nil {
			return "", err
		}
		// A list parses as a tuple rather than a single parenthesized expression.
		parsed, err := sqlglot.ParseOne("("+sql+")", "postgres")
		if err != nil || parsed == nil || parsed.Class != "Paren" || len(parsed.FindAll("Alias")) != 0 {
			return "", fmt.Errorf("expected one SQL default expression")
		}
		return sql, nil
	}
	v, diag := expr.Value(nil)
	if !diag.HasErrors() && !v.IsNull() {
		switch v.Type() {
		case cty.String:
			if !strings.ContainsRune(v.AsString(), 0) {
				return pq.QuoteLiteral(v.AsString()), nil
			}
		case cty.Number:
			return v.AsBigFloat().Text('f', -1), nil
		case cty.Bool:
			return strings.ToUpper(fmt.Sprint(v.True())), nil
		}
	}
	return "", fmt.Errorf("expected a string, number, boolean or sql(\"expression\")")
}

func stringValue(expr hcl.Expression) (string, error) {
	v, diag := expr.Value(nil)
	if diag.HasErrors() || v.IsNull() || v.Type() != cty.String || strings.ContainsRune(v.AsString(), 0) {
		return "", fmt.Errorf("expected a string without NUL bytes")
	}
	return v.AsString(), nil
}

func rawSQL(call *hclsyntax.FunctionCallExpr) (string, error) {
	if len(call.Args) == 1 && !call.ExpandFinal {
		if v, err := stringValue(call.Args[0]); err == nil && strings.TrimSpace(v) != "" {
			return v, nil
		}
	}
	return "", fmt.Errorf("sql() requires one non-empty string")
}
