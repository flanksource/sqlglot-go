package postgres

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/sqlglot"
	"github.com/lib/pq"
)

var permissionIdentifier = regexp.MustCompile(`^[a-zA-Z_\x80-\x{10FFFF}][a-zA-Z_0-9$\x80-\x{10FFFF}]*$`)

func permissionDeclaration(text []rune, tokens []sqlglot.Token, schema string) (migrate.Definition, error) {
	var d migrate.Definition
	word := func(i int) string {
		if i >= len(tokens) {
			return ""
		}
		t := tokens[i]
		return strings.ToLower(string(text[t.Start : t.End+1]))
	}
	ident := func(i int) string {
		if tokens[i].Type == sqlglot.TokIDENTIFIER {
			return tokens[i].Text
		}
		if name := word(i); permissionIdentifier.MatchString(name) {
			return name
		}
		return ""
	}
	p := migrate.FunctionPermission{Grant: word(0) == "grant"}
	preposition := "to"
	if !p.Grant {
		preposition = "from"
	}
	i := 2
	if word(1) == "all" && word(i) == "privileges" {
		i++
	}
	if (word(1) != "execute" && word(1) != "all") || word(i) != "on" || word(i+1) != "function" {
		return d, fmt.Errorf("unsupported %s: expected EXECUTE or ALL [PRIVILEGES] ON FUNCTION", word(0))
	}
	i += 2
	if word(i+1) != "." || word(i+3) != "(" || ident(i) == "" || ident(i+2) == "" {
		return d, fmt.Errorf("expected a schema-qualified function name with argument types")
	}
	d.Kind = "function"
	d.Name = migrate.Name{Schema: ident(i), Name: ident(i + 2)}
	if d.Name.Schema != schema {
		return d, fmt.Errorf("schema %q is outside managed schema %q", d.Name.Schema, schema)
	}
	// Keep type modifiers and multi-word types for PostgreSQL's regprocedure parser.
	i += 3
	start := tokens[i].Start
	depth := 0
	for ; i < len(tokens); i++ {
		switch tokens[i].Type {
		case sqlglot.TokL_PAREN:
			depth++
		case sqlglot.TokR_PAREN:
			depth--
		}
		if depth == 0 {
			break
		}
	}
	if word(i+1) != preposition {
		return d, fmt.Errorf("expected a single function signature followed by %s", strings.ToUpper(preposition))
	}
	p.Signature = atlasdriver.NameString(d.Name) + string(text[start:tokens[i].End+1])
	for i += 2; ; i += 2 {
		if i >= len(tokens) || ident(i) == "" {
			return d, fmt.Errorf("expected PUBLIC or a role name")
		}
		role := ident(i)
		switch word(i) {
		case "public":
			role = ""
		case "current_role", "current_user", "session_user":
			return d, fmt.Errorf("expected a named role, not %s", role)
		}
		p.Roles = append(p.Roles, role)
		if i+1 == len(tokens) {
			break
		}
		if word(i+1) != "," {
			return d, fmt.Errorf("expected comma-separated roles without grant options")
		}
	}
	d.Permissions = []migrate.FunctionPermission{p}
	return d, nil
}

// Resolve only the signature in the shadow. Roles and ACLs belong to the live
// cluster; never create shadow roles or execute the input GRANT/REVOKE there.
func (s *shadowSchema) bindPermissions(ctx context.Context, desired migrate.Schema, prior []migrate.Definition) error {
	for _, group := range desired.Definitions {
		if len(group.Permissions) == 0 {
			continue
		}
		var signatures []string
		var targets []int
		for i := range desired.Definitions {
			d := &desired.Definitions[i]
			if d.Name == group.Name && d.Function != nil && d.CreateSQL != "" {
				signatures = append(signatures, functionSignature(*d))
				targets = append(targets, i)
			}
		}
		byTarget := make([][]migrate.FunctionPermission, len(targets))
		for _, p := range group.Permissions {
			var pos int
			if err := s.tx.QueryRowContext(ctx, `SELECT coalesce(array_position($2::regprocedure[], to_regprocedure($1)),0)`, p.Signature, pq.Array(signatures)).Scan(&pos); err != nil {
				return fmt.Errorf("%s: resolve function %s: %w", p.Source, p.Signature, err)
			}
			if pos == 0 {
				return fmt.Errorf("%s: function %s not declared in the definitions folder", p.Source, p.Signature)
			}
			prior := byTarget[pos-1]
			if len(prior) != 0 && prior[0].File != p.File {
				return fmt.Errorf("%s: permissions for function %s split across files; first declared at %s", p.Source, p.Signature, prior[0].Source)
			}
			byTarget[pos-1] = append(prior, p)
		}
		for i, permissions := range byTarget {
			if len(permissions) > 0 {
				d := &desired.Definitions[targets[i]]
				if err := s.bindFunctionPermissions(ctx, d, permissions); err != nil {
					return err
				}
				old, b := prior[targets[i]].Function.Binding, d.Function.Binding
				if old != nil && len(b.Permissions) > 0 && (old.Baseline != b.Baseline || !slices.Equal(old.Permissions, b.Permissions)) {
					return fmt.Errorf("%s: permissions for function %s changed since preview; plan again", permissions[0].Source, functionSignature(*d))
				}
			}
		}
	}
	return nil
}

// Global defaults replace acldefault; per-schema defaults add grants. For an
// existing function even a NULL proacl means acldefault, not today's defaults.
const functionPermissionSQL = `WITH creator AS (
 SELECT oid FROM pg_roles WHERE rolname=current_user
), defaults AS (
 SELECT d.defaclnamespace, d.defaclacl FROM pg_default_acl d JOIN creator c ON d.defaclrole=c.oid
 WHERE d.defaclobjtype='f'
), acls AS (
 SELECT p.proowner AS owner, coalesce(p.proacl, acldefault('f',p.proowner)) AS acl
 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
 WHERE n.nspname=$1 AND p.proname=$2 AND p.proargtypes::text=$3 AND p.prokind='f'
 UNION ALL
 SELECT c.oid, coalesce(d.defaclacl, acldefault('f',c.oid))
 FROM creator c LEFT JOIN defaults d ON d.defaclnamespace=0 WHERE $3 IS NULL
 UNION ALL
 SELECT c.oid, d.defaclacl FROM creator c, defaults d JOIN pg_namespace n ON n.oid=d.defaclnamespace
 WHERE n.nspname=$1 AND $3 IS NULL
), grants AS (
 SELECT CASE WHEN a.grantee=0 THEN '' ELSE pg_get_userbyid(a.grantee) END AS role, a.grantor<>x.owner AS delegated
 FROM acls x CROSS JOIN LATERAL aclexplode(x.acl) a WHERE a.privilege_type='EXECUTE'
)
SELECT ARRAY(SELECT role FROM grants), ARRAY(SELECT role FROM grants WHERE delegated),
 ARRAY(SELECT r FROM unnest($4::text[]) r WHERE r<>'' AND NOT EXISTS(SELECT FROM pg_roles WHERE rolname::text=r))`

func (s *shadowSchema) bindFunctionPermissions(ctx context.Context, d *migrate.Definition, permissions []migrate.FunctionPermission) error {
	// PUBLIC starts with EXECUTE. For every explicitly named role (including
	// the owner), the last statement determines its entire EXECUTE state.
	want := map[string]bool{"": true}
	sources := map[string]string{"": permissions[0].Source}
	for _, p := range permissions {
		for _, role := range p.Roles {
			want[role] = p.Grant
			sources[role] = p.Source
		}
	}
	roles := slices.Sorted(maps.Keys(want))
	b := d.Function.Binding
	var args any // NULL distinguishes a new function from an existing zero-argument one.
	if b.Baseline != "" {
		args = strings.Trim(b.Identity, "()")
	}
	var actual, delegated, missing pq.StringArray
	target := functionSignature(*d)
	if err := s.live.QueryRowContext(ctx, functionPermissionSQL, d.Name.Schema, d.Name.Name, args, pq.Array(roles)).Scan(&actual, &delegated, &missing); err != nil {
		return fmt.Errorf("%s: read permissions for function %s: %w", permissions[0].Source, target, err)
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s: role %q does not exist", sources[missing[0]], missing[0])
	}
	for _, role := range roles {
		if slices.Contains(actual, role) == want[role] {
			continue
		}
		grantee := "PUBLIC"
		if role != "" {
			grantee = atlasdriver.QuoteIdent(role)
		}
		stmt := "GRANT EXECUTE ON FUNCTION " + target + " TO " + grantee
		if !want[role] {
			if slices.Contains(delegated, role) {
				return fmt.Errorf("%s: cannot revoke delegated EXECUTE grant on function %s from %s", sources[role], target, grantee)
			}
			stmt = "REVOKE EXECUTE ON FUNCTION " + target + " FROM " + grantee
		}
		b.Permissions = append(b.Permissions, migrate.DefinitionStatement{SQL: stmt, Source: sources[role]})
	}
	return nil
}
