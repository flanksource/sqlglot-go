package migrate

import (
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/security"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// roleAttributes are the boolean PostgreSQL role attributes a role block sets.
var roleAttributes = []string{"login", "inherit", "superuser", "create_db", "create_role", "replication", "bypass_rls"}

// securityBlocks are the blocks decoded here, which the schema evaluators never see.
var securityBlocks = []string{"login", "user", "role", "permission"}

func decodeSecurity(files []parsedHCLFile, ctx *hcl.EvalContext) (security.Spec, error) {
	var out security.Spec
	seenRoles := map[string]bool{}
	for _, file := range files {
		for _, block := range file.body.Blocks {
			switch block.Type {
			case "login":
				login, err := decodeLogin(block, ctx)
				if err != nil {
					return out, fmt.Errorf("%s: %w", file.name, err)
				}
				out.Logins = append(out.Logins, login)
			case "user":
				user, err := decodeUser(block, ctx)
				if err != nil {
					return out, fmt.Errorf("%s: %w", file.name, err)
				}
				out.Users = append(out.Users, user)
			case "role":
				role, err := decodeRole(block, ctx)
				if err != nil {
					return out, fmt.Errorf("%s: %w", file.name, err)
				}
				if seenRoles[role.Name] {
					return out, fmt.Errorf("duplicate role %q", role.Name)
				}
				seenRoles[role.Name] = true
				out.Roles = append(out.Roles, role)
			case "permission":
				permissions, err := decodePermission(block, ctx)
				if err != nil {
					return out, fmt.Errorf("%s: %w", file.name, err)
				}
				out.Permissions = append(out.Permissions, permissions...)
			}
		}
	}
	return out, nil
}

// decodeRole keeps only the attributes the block sets, so a partial role
// changes nothing else.
func decodeRole(block *hclsyntax.Block, ctx *hcl.EvalContext) (security.Role, error) {
	if len(block.Labels) != 1 {
		return security.Role{}, fmt.Errorf("role block requires exactly one label")
	}
	r := security.Role{Name: block.Labels[0]}
	for name, attr := range block.Body.Attributes {
		value, diagnostics := attr.Expr.Value(ctx)
		if diagnostics.HasErrors() {
			return r, diagnostics
		}
		var err error
		switch {
		case name == "external":
			r.External, err = boolValue(value)
		case name == "partial":
			r.Partial, err = boolValue(value)
		case slices.Contains(roleAttributes, name):
			var set bool
			if set, err = boolValue(value); err == nil {
				if r.Attributes == nil {
					r.Attributes = map[string]bool{}
				}
				r.Attributes[name] = set
			}
		case name == "conn_limit":
			var limit int64
			limit, err = intValue(value)
			r.ConnLimit = &limit
		case name == "comment":
			var comment string
			comment, err = stringValue(value)
			r.Comment = &comment
		case name == "member_of":
			r.MemberOf, err = refList(value, "role:")
		case name == "databases":
			r.Databases, err = databaseList(value)
		default:
			return r, fmt.Errorf("role %q has unsupported attribute %q", r.Name, name)
		}
		if err != nil {
			return r, fmt.Errorf("role %q attribute %s: %w", r.Name, name, err)
		}
	}
	if r.External && (r.Partial || len(r.Attributes) > 0 || r.ConnLimit != nil || r.Comment != nil || len(r.MemberOf) > 0) {
		return r, fmt.Errorf("role %q is external: it accepts only databases", r.Name)
	}
	return r, nil
}

func decodePermission(block *hclsyntax.Block, ctx *hcl.EvalContext) ([]security.Permission, error) {
	allowed := []string{"to", "for", "privileges", "grantable", "partial", "default", "databases", "for_each"}
	for name := range block.Body.Attributes {
		if !slices.Contains(allowed, name) {
			return nil, fmt.Errorf("permission has unsupported attribute %q", name)
		}
	}
	for _, required := range []string{"to", "for", "privileges"} {
		if _, ok := block.Body.Attributes[required]; !ok {
			return nil, fmt.Errorf("permission is missing %q", required)
		}
	}
	contexts := []*hcl.EvalContext{ctx}
	if attr, ok := block.Body.Attributes["for_each"]; ok {
		value, diagnostics := attr.Expr.Value(ctx)
		if diagnostics.HasErrors() {
			return nil, diagnostics
		}
		contexts = nil
		it := value.ElementIterator()
		for it.Next() {
			_, item := it.Element()
			child := ctx.NewChild()
			child.Variables = map[string]cty.Value{"each": cty.ObjectVal(map[string]cty.Value{"value": item})}
			contexts = append(contexts, child)
		}
	}
	var out []security.Permission
	for _, evalCtx := range contexts {
		p, err := decodeOnePermission(block.Body.Attributes, evalCtx)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func decodeOnePermission(attrs hclsyntax.Attributes, ctx *hcl.EvalContext) (security.Permission, error) {
	values := map[string]cty.Value{}
	for name, attr := range attrs {
		if name == "for_each" {
			continue
		}
		value, diagnostics := attr.Expr.Value(ctx)
		if diagnostics.HasErrors() {
			return security.Permission{}, diagnostics
		}
		values[name] = value
	}
	var p security.Permission
	grantee, err := reference(values["to"])
	if err != nil {
		return p, fmt.Errorf("permission to: %w", err)
	}
	kind, name, isRef := strings.Cut(grantee, ":")
	if values["to"].Type() == cty.String || !isRef {
		kind, name = "", grantee
	}
	p.Grantee = name
	if p.Target, err = reference(values["for"]); err != nil {
		return p, fmt.Errorf("permission for: %w", err)
	}
	if _, err := security.ParseTarget(p.Target); err != nil {
		return p, err
	}
	onServer := p.Target == security.KindServer
	switch {
	case kind != "" && kind != "login" && kind != "user" && kind != "role":
		return p, fmt.Errorf("permission to: expected a role, user or login, got %q", grantee)
	case onServer && kind != "" && kind != "login":
		return p, fmt.Errorf("permission for server: the grantee is a login, not the %s %q", kind, name)
	case !onServer && kind == "login":
		return p, fmt.Errorf("permission for %s: the grantee is a role or user, not the login %q", p.Target, name)
	}
	if value, ok := values["databases"]; ok {
		if onServer {
			return p, fmt.Errorf("permission for server accepts no databases")
		}
		if p.Databases, err = databaseList(value); err != nil {
			return p, fmt.Errorf("permission databases: %w", err)
		}
	}
	if p.Privileges, err = upperList(values["privileges"]); err != nil {
		return p, fmt.Errorf("permission privileges: %w", err)
	}
	if len(p.Privileges) == 0 {
		return p, fmt.Errorf("permission for %s has no privileges", p.Target)
	}
	for name, field := range map[string]*bool{"grantable": &p.Grantable, "partial": &p.Partial, "default": &p.Default} {
		if value, ok := values[name]; ok {
			if *field, err = boolValue(value); err != nil {
				return p, fmt.Errorf("permission %s: %w", name, err)
			}
		}
	}
	return p, nil
}
