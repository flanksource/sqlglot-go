package postgres

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/internal/pgview"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/lib/pq"
)

// CreateStatements renders one view or function decoded from HCL, without a
// catalog or plan. A comment, if declared, is a separate statement.
func CreateStatements(d migrate.Definition) ([]string, error) {
	switch {
	case d.Function != nil:
		out := []string{functionSQL(d)}
		if c := d.Function.Comment; c != nil {
			out = append(out, "COMMENT ON FUNCTION "+functionSignature(d, signatureType)+" IS "+pq.QuoteLiteral(*c))
		}
		return out, nil
	case d.View != nil:
		// An offline caller may run this SQL with a different search_path.
		// An empty default schema exposes unqualified reads, excluding CTEs.
		reads, err := pgview.Dependencies("", d.SQL, nil)
		if err != nil {
			return nil, err
		}
		for _, read := range reads {
			if read.Schema == "" {
				read.Schema = d.Name.Schema
				return nil, fmt.Errorf("offline view %s: qualify relation %q as %s to avoid relying on search_path", atlasdriver.NameString(d.Name), read.Name, atlasdriver.NameString(read))
			}
		}
		out := []string{viewSQL(d, "CREATE VIEW ")}
		if d.View.Comment != "" {
			out = append(out, viewComment(d))
		}
		return out, nil
	default:
		return nil, fmt.Errorf("postgres: expected a view or function declaration, got %q", d.Kind)
	}
}

// RefuseFunctions prevents bundle execution and direct schema diffs from
// silently ignoring functions until the planner can compare them.
func RefuseFunctions(s migrate.Schema) error {
	for _, d := range s.Definitions {
		if d.Function != nil {
			return fmt.Errorf("postgres: function %s supports DDL generation only; plan, preview and apply are not supported", functionSignature(d, signatureType))
		}
	}
	return nil
}

func functionSignature(d migrate.Definition, formatType func(string) string) string {
	var types []string
	for _, a := range d.Function.Args {
		if a.Mode != "OUT" {
			types = append(types, formatType(a.Type))
		}
	}
	return atlasdriver.NameString(d.Name) + "(" + strings.Join(types, ", ") + ")"
}

func functionSQL(d migrate.Definition) string {
	f := d.Function
	args := make([]string, len(f.Args))
	for i, a := range f.Args {
		var parts []string
		if a.Mode != "" {
			parts = append(parts, a.Mode)
		}
		if a.Name != "" {
			parts = append(parts, atlasdriver.QuoteIdent(a.Name))
		}
		parts = append(parts, a.Type)
		if a.Default != "" {
			parts = append(parts, "DEFAULT", a.Default)
		}
		args[i] = strings.Join(parts, " ")
	}
	lines := []string{"CREATE FUNCTION " + atlasdriver.NameString(d.Name) + "(" + strings.Join(args, ", ") + ")"}
	switch {
	case len(f.Table) > 0:
		cols := make([]string, len(f.Table))
		for i, c := range f.Table {
			cols[i] = atlasdriver.QuoteIdent(c.Name) + " " + c.Type
		}
		lines = append(lines, "RETURNS TABLE ("+strings.Join(cols, ", ")+")")
	case f.SetOf:
		lines = append(lines, "RETURNS SETOF "+f.Return)
	case f.Return != "":
		lines = append(lines, "RETURNS "+f.Return)
	}
	lines = append(lines, "LANGUAGE "+f.Language)
	if f.Volatility != "" {
		lines = append(lines, f.Volatility)
	}
	if f.Strict != nil && *f.Strict {
		lines = append(lines, "STRICT")
	} else if f.Strict != nil {
		lines = append(lines, "CALLED ON NULL INPUT")
	}
	if f.Security != "" {
		lines = append(lines, "SECURITY "+f.Security)
	}
	if f.Parallel != "" {
		lines = append(lines, "PARALLEL "+f.Parallel)
	}
	for _, key := range slices.Sorted(maps.Keys(f.Config)) {
		values := make([]string, len(f.Config[key]))
		for i, value := range f.Config[key] {
			values[i] = pq.QuoteLiteral(value)
		}
		lines = append(lines, "SET "+key+" TO "+strings.Join(values, ", "))
	}
	// Include the closing delimiter in the search: even a trailing '$' can
	// close a $$ string one byte too soon.
	tag := "$$"
	for i := 0; strings.Index(d.SQL+tag, tag) != len(d.SQL); i++ {
		tag = fmt.Sprintf("$func%d$", i)
	}
	return strings.Join(append(lines, "AS "+tag+d.SQL+tag), "\n")
}
