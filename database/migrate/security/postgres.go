package security

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/lib/pq"
)

type postgres struct{}

// maintainVersion is the first server_version_num with the MAINTAIN privilege.
const maintainVersion = 170000

func (postgres) Name() string { return "postgres" }

func (postgres) roleAttributes() bool { return true }

func (postgres) defaultOnSchema() bool { return false }

func (postgres) catalog(state State, kind string) (privileges, bool) {
	var allowed []string
	switch kind {
	case KindDatabase:
		allowed = []string{"CONNECT", "CREATE", "TEMPORARY"}
	case KindSchema:
		allowed = []string{"CREATE", "USAGE"}
	case KindTable:
		allowed = []string{"DELETE", "INSERT", "REFERENCES", "SELECT", "TRIGGER", "TRUNCATE", "UPDATE"}
		if state.Version >= maintainVersion {
			allowed = append(allowed, "MAINTAIN")
		}
	case KindColumn:
		allowed = []string{"INSERT", "REFERENCES", "SELECT", "UPDATE"}
	case KindSequence:
		allowed = []string{"SELECT", "UPDATE", "USAGE"}
	default:
		return privileges{}, false
	}
	return privileges{Allowed: allowed, All: allowed}, true
}

func (postgres) validateRole(r Role) error {
	for attribute := range r.Attributes {
		if _, ok := defaultAttributes()[attribute]; !ok {
			return fmt.Errorf("role %q has unsupported attribute %q", r.Name, attribute)
		}
	}
	return nil
}

var postgresAttributeKeywords = map[string]string{
	"superuser": "SUPERUSER", "create_db": "CREATEDB", "create_role": "CREATEROLE", "inherit": "INHERIT",
	"login": "LOGIN", "replication": "REPLICATION", "bypass_rls": "BYPASSRLS",
}

func (postgres) render(state State, a action) (string, error) {
	role, parent := pq.QuoteIdentifier(a.Role), pq.QuoteIdentifier(a.Parent)
	switch a.Kind {
	case createRole:
		return "CREATE ROLE " + role, nil
	case alterRole:
		var words []string
		for _, attribute := range slices.Sorted(maps.Keys(a.Attributes)) {
			keyword := postgresAttributeKeywords[attribute]
			if !a.Attributes[attribute] {
				keyword = "NO" + keyword
			}
			words = append(words, keyword)
		}
		if a.ConnLimit != nil {
			words = append(words, fmt.Sprintf("CONNECTION LIMIT %d", *a.ConnLimit))
		}
		return "ALTER ROLE " + role + " WITH " + strings.Join(words, " "), nil
	case commentRole:
		comment := "NULL"
		if a.Comment != nil && *a.Comment != "" {
			comment = pq.QuoteLiteral(*a.Comment)
		}
		return "COMMENT ON ROLE " + role + " IS " + comment, nil
	case addMember:
		return "GRANT " + parent + " TO " + role, nil
	case dropMember:
		return "REVOKE " + parent + " FROM " + role, nil
	}
	return postgresPrivilegeStatement(state, a)
}

func postgresPrivilegeStatement(state State, a action) (string, error) {
	grantee := pq.QuoteIdentifier(a.Grantee)
	if a.Grantee == Public {
		grantee = Public
	}
	verb, preposition, suffix := "GRANT ", " TO ", ""
	switch a.Kind {
	case grant:
		if a.Grantable {
			suffix = " WITH GRANT OPTION"
		}
	case revoke:
		verb, preposition = "REVOKE ", " FROM "
	case revokeGrantOption:
		verb, preposition = "REVOKE GRANT OPTION FOR ", " FROM "
	default:
		return "", fmt.Errorf("security: unknown action %d", a.Kind)
	}
	t, privileges := a.Target, slices.Clone(a.Privileges)
	schema := pq.QuoteIdentifier(t.Schema)
	var object string
	switch t.Kind {
	case KindDatabase:
		if state.Database == "" {
			return "", errors.New("security: the baseline names no database for a database grant")
		}
		object = "DATABASE " + pq.QuoteIdentifier(state.Database)
	case KindSchema:
		object = "SCHEMA " + schema
	case KindTable:
		object = "TABLE " + schema + "." + pq.QuoteIdentifier(t.Object)
	case KindSequence:
		object = "SEQUENCE " + schema + "." + pq.QuoteIdentifier(t.Object)
	case KindColumn:
		for i := range privileges {
			privileges[i] += " (" + pq.QuoteIdentifier(t.Column) + ")"
		}
		object = "TABLE " + schema + "." + pq.QuoteIdentifier(t.Object)
	case KindDefaultTables, KindDefaultSequences:
		objects := map[string]string{KindDefaultTables: "TABLES", KindDefaultSequences: "SEQUENCES"}[t.Kind]
		return "ALTER DEFAULT PRIVILEGES IN SCHEMA " + schema + " " + verb + strings.Join(privileges, ", ") + " ON " + objects + preposition + grantee + suffix, nil
	default:
		return "", fmt.Errorf("security: cannot grant on %s", t)
	}
	return verb + strings.Join(privileges, ", ") + " ON " + object + preposition + grantee + suffix, nil
}

// postgresGrantsQuery lists the privileges in scope of the grantees in $2,
// leaving out each owner's own: the database, schema $1, its relations and
// their columns, and the default privileges of the objects the current user
// creates in it.
const postgresGrantsQuery = `
WITH acl AS (
  SELECT 'database' AS target, x.grantee, x.privilege_type, x.is_grantable, d.datdba AS owner
  FROM pg_database d CROSS JOIN LATERAL aclexplode(COALESCE(d.datacl, acldefault('d', d.datdba))) x
  WHERE d.datname = current_database()
  UNION ALL
  SELECT 'schema:' || n.nspname, x.grantee, x.privilege_type, x.is_grantable, n.nspowner
  FROM pg_namespace n CROSS JOIN LATERAL aclexplode(COALESCE(n.nspacl, acldefault('n', n.nspowner))) x
  WHERE n.nspname = $1
  UNION ALL
  SELECT CASE WHEN c.relkind = 'S' THEN 'sequence:' ELSE 'table:' END || n.nspname || '.' || c.relname,
    x.grantee, x.privilege_type, x.is_grantable, c.relowner
  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
  CROSS JOIN LATERAL aclexplode(COALESCE(c.relacl, acldefault(CASE WHEN c.relkind = 'S' THEN 's'::"char" ELSE 'r'::"char" END, c.relowner))) x
  WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S')
  UNION ALL
  SELECT 'column:' || n.nspname || '.' || c.relname || '.' || a.attname, x.grantee, x.privilege_type, x.is_grantable, c.relowner
  FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
  CROSS JOIN LATERAL aclexplode(a.attacl) x
  WHERE n.nspname = $1 AND a.attnum > 0 AND NOT a.attisdropped AND a.attacl IS NOT NULL
  UNION ALL
  SELECT CASE d.defaclobjtype WHEN 'r' THEN 'default-tables:' ELSE 'default-sequences:' END || n.nspname,
    x.grantee, x.privilege_type, x.is_grantable, 0::oid
  FROM pg_default_acl d JOIN pg_namespace n ON n.oid = d.defaclnamespace CROSS JOIN LATERAL aclexplode(d.defaclacl) x
  WHERE n.nspname = $1 AND d.defaclobjtype IN ('r', 'S') AND d.defaclrole = (SELECT oid FROM pg_roles WHERE rolname = current_user)
)
SELECT acl.target, COALESCE(r.rolname, 'PUBLIC'), upper(acl.privilege_type), acl.is_grantable
FROM acl LEFT JOIN pg_roles r ON r.oid = acl.grantee
WHERE acl.grantee <> acl.owner AND COALESCE(r.rolname, 'PUBLIC') = ANY($2)`

const postgresRolesQuery = `
SELECT r.rolname, r.rolsuper, r.rolinherit, r.rolcreaterole, r.rolcreatedb, r.rolcanlogin, r.rolreplication, r.rolbypassrls,
  r.rolconnlimit, shobj_description(r.oid, 'pg_authid'),
  ARRAY(SELECT p.rolname FROM pg_auth_members m JOIN pg_roles p ON p.oid = m.roleid WHERE m.member = r.oid ORDER BY 1)
FROM pg_roles r WHERE r.rolname = ANY($1)`

func (postgres) inspect(ctx context.Context, q querier, req inspectRequest) (State, error) {
	var state State
	if err := q.QueryRowContext(ctx, `SELECT current_database(), current_setting('server_version_num')::int`).Scan(&state.Database, &state.Version); err != nil {
		return state, fmt.Errorf("security: read database: %w", err)
	}
	var err error
	// The schema step creates the ownership ledger after security planning.
	// Wildcard grants must never expand to this internal table on replay.
	if state.Tables, err = queryStrings(ctx, q, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'v', 'm', 'f') AND c.relname <> 'schema_migration_definitions'`, req.Schema); err != nil {
		return state, fmt.Errorf("security: list tables: %w", err)
	}
	if state.Sequences, err = queryStrings(ctx, q, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relkind = 'S'`, req.Schema); err != nil {
		return state, fmt.Errorf("security: list sequences: %w", err)
	}
	grantees := pq.Array(req.Grantees)
	if state.Principals, err = queryStrings(ctx, q, `SELECT rolname FROM pg_roles WHERE rolname = ANY($1)`, grantees); err != nil {
		return state, fmt.Errorf("security: list roles: %w", err)
	}
	if state.Roles, err = postgresRoles(ctx, q, grantees); err != nil {
		return state, err
	}
	state.Grants, err = queryGrants(ctx, q, postgresGrantsQuery, req.Schema, grantees)
	return state, err
}

func postgresRoles(ctx context.Context, q querier, names any) (_ []RoleState, returnErr error) {
	rows, err := q.QueryContext(ctx, postgresRolesQuery, names)
	if err != nil {
		return nil, fmt.Errorf("security: read roles: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	var out []RoleState
	for rows.Next() {
		var r RoleState
		var super, inherit, createRole, createDB, login, replication, bypass bool
		var comment *string
		var memberOf pq.StringArray
		if err := rows.Scan(&r.Name, &super, &inherit, &createRole, &createDB, &login, &replication, &bypass, &r.ConnLimit, &comment, &memberOf); err != nil {
			return nil, fmt.Errorf("security: read roles: %w", err)
		}
		r.Attributes = map[string]bool{
			"superuser": super, "inherit": inherit, "create_role": createRole, "create_db": createDB,
			"login": login, "replication": replication, "bypass_rls": bypass,
		}
		r.Comment = comment
		if len(memberOf) > 0 {
			r.MemberOf = memberOf
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func queryStrings(ctx context.Context, q querier, query string, args ...any) (_ []string, returnErr error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	var out []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	sort.Strings(out)
	return out, rows.Err()
}

// queryGrants reads rows of target, grantee, privilege and grantable.
func queryGrants(ctx context.Context, q querier, query string, args ...any) (_ []Grant, returnErr error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("security: read grants: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	var out []Grant
	for rows.Next() {
		var g Grant
		if err := rows.Scan(&g.Target, &g.Grantee, &g.Privilege, &g.Grantable); err != nil {
			return nil, fmt.Errorf("security: read grants: %w", err)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
