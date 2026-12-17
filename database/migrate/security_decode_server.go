package migrate

import (
	"fmt"

	"github.com/flanksource/sqlglot-go/database/migrate/security"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

func decodeLogin(block *hclsyntax.Block, ctx *hcl.EvalContext) (security.Login, error) {
	var l security.Login
	if len(block.Labels) != 1 {
		return l, fmt.Errorf("login block requires exactly one label")
	}
	l.Name = block.Labels[0]
	for name, attr := range block.Body.Attributes {
		value, diagnostics := attr.Expr.Value(ctx)
		if diagnostics.HasErrors() {
			return l, diagnostics
		}
		var err error
		switch name {
		case "external":
			l.External, err = boolValue(value)
		case "partial":
			l.Partial, err = boolValue(value)
		case "password_hash":
			l.PasswordHash, err = stringValue(value)
		case "password":
			return l, fmt.Errorf("login %q: a plain password would be written to the plan file: declare password_hash, or neither to have one generated", l.Name)
		case "disabled":
			var disabled bool
			disabled, err = boolValue(value)
			l.Disabled = &disabled
		case "default_database":
			var database string
			database, err = stringValue(value)
			l.DefaultDatabase = &database
		case "member_of":
			l.MemberOf, err = stringList(value)
		default:
			return l, fmt.Errorf("login %q has unsupported attribute %q", l.Name, name)
		}
		if err != nil {
			return l, fmt.Errorf("login %q attribute %s: %w", l.Name, name, err)
		}
	}
	return l, nil
}

func decodeUser(block *hclsyntax.Block, ctx *hcl.EvalContext) (security.User, error) {
	var u security.User
	if len(block.Labels) != 1 {
		return u, fmt.Errorf("user block requires exactly one label")
	}
	u.Name = block.Labels[0]
	for name, attr := range block.Body.Attributes {
		value, diagnostics := attr.Expr.Value(ctx)
		if diagnostics.HasErrors() {
			return u, diagnostics
		}
		var err error
		switch name {
		case "external":
			u.External, err = boolValue(value)
		case "partial":
			u.Partial, err = boolValue(value)
		case "login":
			u.Login, err = loginName(value)
		case "member_of":
			u.MemberOf, err = refList(value, "role:")
		case "databases":
			u.Databases, err = databaseList(value)
		default:
			return u, fmt.Errorf("user %q has unsupported attribute %q", u.Name, name)
		}
		if err != nil {
			return u, fmt.Errorf("user %q attribute %s: %w", u.Name, name, err)
		}
	}
	return u, nil
}

// loginName is a login reference, or the name of a login managed elsewhere.
func loginName(value cty.Value) (string, error) {
	if value.Type() == cty.String {
		return stringValue(value)
	}
	names, err := refList(cty.TupleVal([]cty.Value{value}), "login:")
	if err != nil {
		return "", err
	}
	return names[0], nil
}

func databaseList(value cty.Value) ([]string, error) {
	out, err := stringList(value)
	if err == nil && len(out) == 0 {
		err = fmt.Errorf("expected at least one database pattern")
	}
	return out, err
}
