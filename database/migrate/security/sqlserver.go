package security

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type sqlServer struct{}

// sqlServerPublic is the database role every user belongs to.
const sqlServerPublic = "public"

func (sqlServer) Name() string { return "sqlserver" }

func (sqlServer) roleAttributes() bool { return false }

func (sqlServer) defaultOnSchema() bool { return true }

// catalog lists the permissions a block may name. ALL follows SQL Server's own
// deprecated ALL where it has one, and the data permissions on a schema.
func (sqlServer) catalog(_ State, kind string) (privileges, bool) {
	switch kind {
	case KindServer:
		return privileges{Allowed: sqlServerServerPermissions}, true
	case KindDatabase:
		return privileges{
			Allowed: []string{"ALTER", "BACKUP DATABASE", "BACKUP LOG", "CONNECT", "CONTROL", "CREATE DEFAULT", "CREATE FUNCTION", "CREATE PROCEDURE", "CREATE RULE", "CREATE SCHEMA", "CREATE TABLE", "CREATE TYPE", "CREATE VIEW", "DELETE", "EXECUTE", "INSERT", "REFERENCES", "SELECT", "SHOWPLAN", "UPDATE", "VIEW DATABASE STATE", "VIEW DEFINITION"},
			All:     []string{"BACKUP DATABASE", "BACKUP LOG", "CREATE DEFAULT", "CREATE FUNCTION", "CREATE PROCEDURE", "CREATE RULE", "CREATE TABLE", "CREATE VIEW"},
		}, true
	case KindSchema:
		return privileges{
			Allowed: []string{"ALTER", "CONTROL", "DELETE", "EXECUTE", "INSERT", "REFERENCES", "SELECT", "UPDATE", "VIEW DEFINITION"},
			All:     []string{"DELETE", "EXECUTE", "INSERT", "REFERENCES", "SELECT", "UPDATE"},
		}, true
	case KindTable:
		return privileges{
			Allowed: []string{"ALTER", "CONTROL", "DELETE", "INSERT", "REFERENCES", "SELECT", "UPDATE", "VIEW DEFINITION"},
			All:     []string{"DELETE", "INSERT", "REFERENCES", "SELECT", "UPDATE"},
		}, true
	case KindColumn:
		all := []string{"REFERENCES", "SELECT", "UPDATE"}
		return privileges{Allowed: all, All: all}, true
	}
	return privileges{}, false
}

func (sqlServer) validateRole(r Role) error {
	if len(r.Attributes) > 0 || r.ConnLimit != nil || r.Comment != nil {
		return fmt.Errorf("role %q: SQL Server roles accept only external, partial, member_of and databases", r.Name)
	}
	if r.Name == Public {
		return fmt.Errorf("role %q: declare grants to PUBLIC with `to = PUBLIC`", r.Name)
	}
	return nil
}

// placeholders is the parameter list @p<first>..@p<first+n-1>, or NULL when
// n is zero, for an IN clause.
func placeholders(first, n int) string {
	if n == 0 {
		return "NULL"
	}
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("@p%d", first+i)
	}
	return strings.Join(out, ", ")
}

func anys(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

func sqlServerQuote(name string) string { return "[" + strings.ReplaceAll(name, "]", "]]") + "]" }

func sqlServerPrincipal(name string) string {
	if name == Public {
		return sqlServerPublic
	}
	return sqlServerQuote(name)
}

func (d sqlServer) render(_ State, a action) (string, error) {
	statement, err := d.statement(a)
	if err != nil {
		return "", err
	}
	database := a.Database
	if a.Target.Kind == KindServer {
		// Server permissions can only be granted from master.
		database = "master"
	}
	if database == "" {
		return statement, nil
	}
	return sqlServerIn(database, statement), nil
}

func (sqlServer) statement(a action) (string, error) {
	if statement, ok := renderSQLServerLogin(a); ok {
		return statement, nil
	}
	alterRoleOf := "ALTER ROLE "
	if a.Server {
		alterRoleOf = "ALTER SERVER ROLE "
	}
	role, parent := sqlServerQuote(a.Role), sqlServerQuote(a.Parent)
	switch a.Kind {
	case createRole:
		return "CREATE ROLE " + role, nil
	case addMember:
		return alterRoleOf + parent + " ADD MEMBER " + role, nil
	case dropMember:
		return alterRoleOf + parent + " DROP MEMBER " + role, nil
	case alterRole, commentRole:
		return "", fmt.Errorf("security: SQL Server roles have no attributes or comments (role %q)", a.Role)
	}
	t := a.Target
	var on string
	switch t.Kind {
	case KindDatabase, KindServer:
	case KindSchema:
		on = " ON SCHEMA::" + sqlServerQuote(t.Schema)
	case KindTable:
		on = " ON OBJECT::" + sqlServerQuote(t.Schema) + "." + sqlServerQuote(t.Object)
	case KindColumn:
		on = " ON OBJECT::" + sqlServerQuote(t.Schema) + "." + sqlServerQuote(t.Object) + " (" + sqlServerQuote(t.Column) + ")"
	default:
		return "", fmt.Errorf("security: SQL Server cannot grant on %s", t)
	}
	grantee, privileges := sqlServerPrincipal(a.Grantee), strings.Join(a.Privileges, ", ")
	switch a.Kind {
	case grant:
		statement := "GRANT " + privileges + on + " TO " + grantee
		if a.Grantable {
			statement += " WITH GRANT OPTION"
		}
		return statement, nil
	case revoke:
		statement := "REVOKE " + privileges + on + " FROM " + grantee
		if a.Grantable {
			// A grant WITH GRANT OPTION can only be revoked with CASCADE.
			statement += " CASCADE"
		}
		return statement, nil
	case revokeGrantOption:
		return "REVOKE GRANT OPTION FOR " + privileges + on + " FROM " + grantee + " CASCADE", nil
	}
	return "", fmt.Errorf("security: unknown action %d", a.Kind)
}

// sqlServerGrantsQuery lists the GRANT and GRANT WITH GRANT OPTION permissions
// of the principals in the list from @p2 on the database, schema @p1, and
// its tables, views and their columns.
const sqlServerGrantsQuery = `
SELECT CASE
    WHEN p.class = 0 THEN 'database'
    WHEN p.class = 3 THEN 'schema:' + s.name
    WHEN p.minor_id = 0 THEN 'table:' + os.name + '.' + o.name
    ELSE 'column:' + os.name + '.' + o.name + '.' + c.name
  END,
  CASE WHEN pr.name = 'public' THEN 'PUBLIC' ELSE pr.name END,
  p.permission_name, CAST(CASE WHEN p.state = 'W' THEN 1 ELSE 0 END AS bit)
FROM sys.database_permissions p
JOIN sys.database_principals pr ON pr.principal_id = p.grantee_principal_id
LEFT JOIN sys.schemas s ON p.class = 3 AND s.schema_id = p.major_id
LEFT JOIN sys.objects o ON p.class = 1 AND o.object_id = p.major_id
LEFT JOIN sys.schemas os ON os.schema_id = o.schema_id
LEFT JOIN sys.columns c ON p.class = 1 AND p.minor_id <> 0 AND c.object_id = p.major_id AND c.column_id = p.minor_id
WHERE p.state IN ('G', 'W')
  AND pr.name IN (%s)
  AND (p.class = 0 OR (p.class = 3 AND s.name = @p1) OR (p.class = 1 AND os.name = @p1 AND o.type IN ('U', 'V')))`

const sqlServerRolesQuery = `
SELECT r.name, m.name, CAST(CASE WHEN r.type = 'R' THEN 0 ELSE 1 END AS bit), sp.name
FROM sys.database_principals r
LEFT JOIN sys.server_principals sp ON sp.sid = r.sid AND r.type IN ('S', 'U', 'G')
LEFT JOIN sys.database_role_members rm ON rm.member_principal_id = r.principal_id
LEFT JOIN sys.database_principals m ON m.principal_id = rm.role_principal_id
WHERE r.type IN ('R', 'S', 'U', 'G') AND (r.name IN (%s) OR sp.name IN (%s))
ORDER BY r.name, m.name`

func (sqlServer) inspect(ctx context.Context, q querier, req inspectRequest) (State, error) {
	var state State
	names := sqlServerNames(req.Grantees)
	if state.Database = req.Database; state.Database == "" {
		if err := q.QueryRowContext(ctx, `SELECT DB_NAME()`).Scan(&state.Database); err != nil {
			return state, fmt.Errorf("security: read database: %w", err)
		}
	}
	var err error
	if state.Tables, err = queryStrings(ctx, q, systemViews(req.Database, `SELECT o.name FROM sys.objects o JOIN sys.schemas s ON s.schema_id = o.schema_id WHERE s.name = @p1 AND o.type IN ('U', 'V')`), req.Schema); err != nil {
		return state, fmt.Errorf("security: list tables: %w", err)
	}
	if state.Principals, err = queryStrings(ctx, q, systemViews(req.Database, `SELECT CASE WHEN name = 'public' THEN 'PUBLIC' ELSE name END FROM sys.database_principals WHERE name IN (`+placeholders(1, len(names))+`)`), anys(names)...); err != nil {
		return state, fmt.Errorf("security: list principals: %w", err)
	}
	if state.Roles, err = sqlServerRoles(ctx, q, systemViews(req.Database, fmt.Sprintf(sqlServerRolesQuery, placeholders(1, len(names)), placeholders(len(names)+1, len(req.Logins)))), anys(slices.Concat(names, req.Logins))...); err != nil {
		return state, err
	}
	state.Grants, err = queryGrants(ctx, q, systemViews(req.Database, fmt.Sprintf(sqlServerGrantsQuery, placeholders(2, len(names)))), append([]any{req.Schema}, anys(names)...)...)
	return state, err
}

// sqlServerRoles reads rows of principal, role it is in, whether it is a user, and its login.
func sqlServerRoles(ctx context.Context, q querier, query string, args ...any) (_ []RoleState, returnErr error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("security: read roles: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	var out []RoleState
	for rows.Next() {
		var name string
		var parent, login *string
		var user bool
		if err := rows.Scan(&name, &parent, &user, &login); err != nil {
			return nil, fmt.Errorf("security: read roles: %w", err)
		}
		if len(out) == 0 || out[len(out)-1].Name != name {
			out = append(out, RoleState{Name: name, User: user})
			if login != nil {
				out[len(out)-1].Login = *login
			}
		}
		if parent != nil {
			out[len(out)-1].MemberOf = append(out[len(out)-1].MemberOf, *parent)
		}
	}
	return out, rows.Err()
}
