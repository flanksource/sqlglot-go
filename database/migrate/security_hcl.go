package migrate

import (
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/database/migrate/security"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/gocty"
)

type parsedHCLFile struct {
	name string
	data []byte
	body *hclsyntax.Body
}

// hclSource is where a bundle's HCL is read from and how its target evaluates it.
type hclSource struct {
	FS         fs.FS
	Dir        string
	Input      map[string]cty.Value
	AllowEmpty bool
	Dialect    string
}

// loadedHCL is a bundle's HCL, read and checked before the database is touched.
type loadedHCL struct {
	FS fs.FS
	// Parser holds the files the schema evaluator reads.
	Parser   *hclparse.Parser
	Security security.Spec
	// Declared are the tables and sequences the bundle declares.
	Declared security.Objects
	// Partial names the tables declared `partial = true`.
	Partial    map[string]bool
	Properties atlasdriver.TableProperties
}

func loadHCL(src hclSource) (loadedHCL, error) {
	files, err := readHCLFiles(src)
	if err != nil {
		return loadedHCL{}, err
	}
	ctx := securityEvalContext(files, src.Input)
	spec, err := decodeSecurity(files, ctx)
	if err != nil {
		return loadedHCL{}, err
	}
	if err := refuseDuplicateTables(files); err != nil {
		return loadedHCL{}, err
	}
	repeated, err := repeatedSchemaBlocks(files)
	if err != nil {
		return loadedHCL{}, err
	}
	out := loadedHCL{FS: src.FS, Parser: hclparse.NewParser(), Security: spec, Partial: map[string]bool{}, Properties: atlasdriver.TableProperties{}}
	for _, file := range files {
		for _, block := range file.body.Blocks {
			if n := len(block.Labels); n > 0 && block.Type == "table" {
				out.Declared.Tables = append(out.Declared.Tables, block.Labels[n-1])
			} else if n > 0 && block.Type == "sequence" {
				out.Declared.Sequences = append(out.Declared.Sequences, block.Labels[n-1])
			}
		}
		partial, err := atlasdriver.ReadPartial(file.name, file.body, ctx)
		if err != nil {
			return loadedHCL{}, err
		}
		for name := range atlasdriver.PartialNames(partial) {
			out.Partial[name] = true
		}
		source := evaluableSource(file, repeated)
		if src.Dialect != "sqlserver" { // The SQL Server evaluator reads partial itself.
			source = atlasdriver.BlankPartial(source, partial)
		}
		if err := out.Properties.Read(src.Dialect, file.body, ctx, source); err != nil {
			return loadedHCL{}, err
		}
		if _, diagnostics := out.Parser.ParseHCL(source, file.name); diagnostics.HasErrors() {
			return loadedHCL{}, diagnostics
		}
	}
	return out, nil
}

// securityRequest is what the bundle declares about security, its targets
// moved from the declared schema onto schema.
func (l loadedHCL) securityRequest(dialect, schema string) security.PlanRequest {
	from := defaultSchema
	if dialect == "sqlserver" {
		from = sqlServerSchema
	}
	return security.PlanRequest{Dialect: dialect, Schema: schema, Spec: l.Security.WithSchema(from, schema), Declared: l.Declared}
}

func readHCLFiles(src hclSource) ([]parsedHCLFile, error) {
	var files []parsedHCLFile
	schemaFS, dir := src.FS, src.Dir
	err := fs.WalkDir(schemaFS, dir, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || strings.ToLower(path.Ext(name)) != ".hcl" {
			return nil
		}
		data, err := fs.ReadFile(schemaFS, name)
		if err != nil {
			return fmt.Errorf("read HCL %s: %w", name, err)
		}
		file, diagnostics := hclsyntax.ParseConfig(data, name, hcl.Pos{Line: 1, Column: 1})
		if diagnostics.HasErrors() {
			return diagnostics
		}
		files = append(files, parsedHCLFile{name: name, data: data, body: file.Body.(*hclsyntax.Body)})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load HCL schemas: %w", err)
	}
	if len(files) == 0 && !src.AllowEmpty {
		return nil, fmt.Errorf("no HCL schema files found in %q", dir)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	return files, nil
}

func securityEvalContext(files []parsedHCLFile, input map[string]cty.Value) *hcl.EvalContext {
	schemas := map[string]cty.Value{}
	tables := map[string]cty.Value{}
	qualifiedTables := map[string]map[string]cty.Value{}
	sequences := map[string]cty.Value{}
	qualifiedSequences := map[string]map[string]cty.Value{}
	roles := map[string]cty.Value{}
	logins := map[string]cty.Value{}
	users := map[string]cty.Value{}
	for _, file := range files {
		for _, block := range file.body.Blocks {
			if len(block.Labels) == 0 {
				continue
			}
			name := block.Labels[len(block.Labels)-1]
			qualifier := ""
			if len(block.Labels) > 1 {
				qualifier = block.Labels[0]
			}
			switch block.Type {
			case "schema":
				schemas[name] = refValue("schema:" + name)
			case "role":
				roles[name] = refValue("role:" + name)
			case "login":
				logins[name] = refValue("login:" + name)
			case "user":
				users[name] = refValue("user:" + name)
			case "table":
				schemaName := blockSchema(block, "public")
				columns := map[string]cty.Value{}
				for _, child := range block.Body.Blocks {
					if child.Type == "column" && len(child.Labels) > 0 {
						columns[child.Labels[0]] = refValue("column:" + schemaName + "." + name + "." + child.Labels[0])
					}
				}
				table := cty.ObjectVal(map[string]cty.Value{
					"__ref":  cty.StringVal("table:" + schemaName + "." + name),
					"column": objectValue(columns),
				})
				if qualifier == "" {
					tables[name] = table
				} else {
					if qualifiedTables[qualifier] == nil {
						qualifiedTables[qualifier] = map[string]cty.Value{}
					}
					qualifiedTables[qualifier][name] = table
				}
			case "sequence":
				schemaName := blockSchema(block, "public")
				sequence := refValue("sequence:" + schemaName + "." + name)
				if qualifier == "" {
					sequences[name] = sequence
				} else {
					if qualifiedSequences[qualifier] == nil {
						qualifiedSequences[qualifier] = map[string]cty.Value{}
					}
					qualifiedSequences[qualifier][name] = sequence
				}
			}
		}
	}
	for qualifier, values := range qualifiedTables {
		tables[qualifier] = objectValue(values)
	}
	for qualifier, values := range qualifiedSequences {
		sequences[qualifier] = objectValue(values)
	}
	if len(schemas) == 1 {
		for name := range schemas {
			tables[security.Star] = refValue("table:" + name + "." + security.Star)
			sequences[security.Star] = refValue("sequence:" + name + "." + security.Star)
		}
	}
	vars := map[string]cty.Value{
		"schema":     objectValue(schemas),
		"table":      objectValue(tables),
		"sequence":   objectValue(sequences),
		"role":       objectValue(roles),
		"login":      objectValue(logins),
		"user":       objectValue(users),
		"server":     refValue(security.KindServer),
		"database":   refValue(security.KindDatabase),
		"var":        objectValue(input),
		"PUBLIC":     cty.StringVal("PUBLIC"),
		"ALL":        cty.StringVal("ALL"),
		"SELECT":     cty.StringVal("SELECT"),
		"INSERT":     cty.StringVal("INSERT"),
		"UPDATE":     cty.StringVal("UPDATE"),
		"DELETE":     cty.StringVal("DELETE"),
		"TRUNCATE":   cty.StringVal("TRUNCATE"),
		"REFERENCES": cty.StringVal("REFERENCES"),
		"TRIGGER":    cty.StringVal("TRIGGER"),
		"CREATE":     cty.StringVal("CREATE"),
		"USAGE":      cty.StringVal("USAGE"),
		"MAINTAIN":   cty.StringVal("MAINTAIN"),
		"CONNECT":    cty.StringVal("CONNECT"),
		"TEMPORARY":  cty.StringVal("TEMPORARY"),
		"EXECUTE":    cty.StringVal("EXECUTE"),
		"ALTER":      cty.StringVal("ALTER"),
		"CONTROL":    cty.StringVal("CONTROL"),
		"SHOWPLAN":   cty.StringVal("SHOWPLAN"),
	}
	return &hcl.EvalContext{Variables: vars}
}

func blockSchema(block *hclsyntax.Block, fallback string) string {
	attr, ok := block.Body.Attributes["schema"]
	if !ok {
		return fallback
	}
	traversal, diagnostics := hcl.AbsTraversalForExpr(attr.Expr)
	if diagnostics.HasErrors() || len(traversal) < 2 {
		return fallback
	}
	if root, ok := traversal[0].(hcl.TraverseRoot); !ok || root.Name != "schema" {
		return fallback
	}
	if step, ok := traversal[1].(hcl.TraverseAttr); ok {
		return step.Name
	}
	return fallback
}

func refValue(ref string) cty.Value {
	return cty.ObjectVal(map[string]cty.Value{"__ref": cty.StringVal(ref)})
}

func objectValue(values map[string]cty.Value) cty.Value {
	if len(values) == 0 {
		return cty.EmptyObjectVal
	}
	return cty.ObjectVal(values)
}

func reference(value cty.Value) (string, error) {
	if value.Type() == cty.String {
		return value.AsString(), nil
	}
	if value.IsNull() || !value.IsKnown() || !value.Type().IsObjectType() {
		return "", fmt.Errorf("expected an object reference or string")
	}
	ref := value.GetAttr("__ref")
	if ref.Type() != cty.String {
		return "", fmt.Errorf("invalid object reference")
	}
	return ref.AsString(), nil
}

func refList(value cty.Value, prefix string) ([]string, error) {
	if value.IsNull() || !value.CanIterateElements() {
		return nil, fmt.Errorf("expected a list of %s references", prefix)
	}
	var out []string
	it := value.ElementIterator()
	for it.Next() {
		_, item := it.Element()
		ref, err := reference(item)
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(ref, prefix) {
			return nil, fmt.Errorf("expected %s reference, got %q", prefix, ref)
		}
		out = append(out, strings.TrimPrefix(ref, prefix))
	}
	return out, nil
}

func upperList(value cty.Value) ([]string, error) {
	out, err := stringList(value)
	for i := range out {
		out[i] = strings.ToUpper(out[i])
	}
	return out, err
}

func stringList(value cty.Value) ([]string, error) {
	if value.IsNull() || !value.CanIterateElements() {
		return nil, fmt.Errorf("expected a list of strings")
	}
	var out []string
	it := value.ElementIterator()
	for it.Next() {
		_, item := it.Element()
		v, err := stringValue(item)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func stringValue(value cty.Value) (string, error) {
	if value.Type() != cty.String || value.IsNull() || !value.IsKnown() {
		return "", fmt.Errorf("expected string")
	}
	return value.AsString(), nil
}

func boolValue(value cty.Value) (bool, error) {
	if value.Type() != cty.Bool || value.IsNull() || !value.IsKnown() {
		return false, fmt.Errorf("expected boolean")
	}
	return value.True(), nil
}

func intValue(value cty.Value) (int64, error) {
	if value.Type() != cty.Number || value.IsNull() || !value.IsKnown() {
		return 0, fmt.Errorf("expected number")
	}
	var result int64
	if err := gocty.FromCtyValue(value, &result); err != nil {
		return 0, err
	}
	return result, nil
}
