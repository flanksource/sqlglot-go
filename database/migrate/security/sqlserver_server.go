package security

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// sqlServerServerPermissions are the permissions of class SERVER.
var sqlServerServerPermissions = []string{
	"ADMINISTER BULK OPERATIONS", "ALTER ANY AVAILABILITY GROUP", "ALTER ANY CONNECTION", "ALTER ANY CREDENTIAL",
	"ALTER ANY DATABASE", "ALTER ANY ENDPOINT", "ALTER ANY EVENT NOTIFICATION", "ALTER ANY EVENT SESSION",
	"ALTER ANY LINKED SERVER", "ALTER ANY LOGIN", "ALTER ANY SERVER AUDIT", "ALTER ANY SERVER ROLE", "ALTER RESOURCES",
	"ALTER SERVER STATE", "ALTER SETTINGS", "ALTER TRACE", "AUTHENTICATE SERVER", "CONNECT ANY DATABASE", "CONNECT SQL",
	"CONTROL SERVER", "CREATE ANY DATABASE", "CREATE AVAILABILITY GROUP", "CREATE DDL EVENT NOTIFICATION",
	"CREATE ENDPOINT", "CREATE SERVER ROLE", "CREATE TRACE EVENT NOTIFICATION", "EXTERNAL ACCESS ASSEMBLY",
	"IMPERSONATE ANY LOGIN", "SELECT ALL USER SECURABLES", "SHUTDOWN", "UNSAFE ASSEMBLY", "VIEW ANY DATABASE",
	"VIEW ANY DEFINITION", "VIEW ANY ERROR LOG", "VIEW ANY PERFORMANCE DEFINITION", "VIEW ANY SECURITY DEFINITION",
	"VIEW SERVER PERFORMANCE STATE", "VIEW SERVER SECURITY STATE", "VIEW SERVER STATE",
}

// sqlServerIn runs statement in another database without moving the session,
// which holds the migration lock of its own database.
func sqlServerIn(database, statement string) string {
	return "EXEC " + sqlServerQuote(database) + ".sys.sp_executesql N'" + strings.ReplaceAll(statement, "'", "''") + "'"
}

// systemViews points the sys views of a query at a database, or leaves them on
// the session's own when database is empty.
func systemViews(database, query string) string {
	if database == "" {
		return query
	}
	return strings.ReplaceAll(query, " sys.", " "+sqlServerQuote(database)+".sys.")
}

func renderSQLServerLogin(a action) (string, bool) {
	name := sqlServerQuote(a.Role)
	switch a.Kind {
	case createLogin:
		if a.PasswordHash == "" {
			return "CREATE LOGIN " + name + " WITH PASSWORD = " + generatedPassword, true
		}
		return "CREATE LOGIN " + name + " WITH PASSWORD = " + a.PasswordHash + " HASHED", true
	case setPassword:
		return "ALTER LOGIN " + name + " WITH PASSWORD = " + a.PasswordHash + " HASHED", true
	case setDefaultDatabase:
		return "ALTER LOGIN " + name + " WITH DEFAULT_DATABASE = " + sqlServerQuote(a.Parent), true
	case enableLogin:
		return "ALTER LOGIN " + name + " ENABLE", true
	case disableLogin:
		return "ALTER LOGIN " + name + " DISABLE", true
	case createUser:
		return "CREATE USER " + name + " FOR LOGIN " + sqlServerQuote(a.Parent), true
	case mapUser:
		return "ALTER USER " + name + " WITH LOGIN = " + sqlServerQuote(a.Parent), true
	}
	return "", false
}

const sqlServerLoginsQuery = `
SELECT p.name, p.is_disabled, COALESCE(p.default_database_name, 'master'), l.password_hash
FROM sys.server_principals p
LEFT JOIN sys.sql_logins l ON l.principal_id = p.principal_id
WHERE p.type IN ('S', 'U', 'G') AND p.name IN (%s)
ORDER BY p.name`

const sqlServerServerRolesQuery = `
SELECT p.name, r.name, CAST(0 AS bit), NULL
FROM sys.server_principals p
LEFT JOIN sys.server_role_members rm ON rm.member_principal_id = p.principal_id
LEFT JOIN sys.server_principals r ON r.principal_id = rm.role_principal_id
WHERE p.name IN (%s)
ORDER BY p.name, r.name`

const sqlServerServerGrantsQuery = `
SELECT 'server', CASE WHEN pr.name = 'public' THEN 'PUBLIC' ELSE pr.name END, p.permission_name,
  CAST(CASE WHEN p.state = 'W' THEN 1 ELSE 0 END AS bit)
FROM sys.server_permissions p
JOIN sys.server_principals pr ON pr.principal_id = p.grantee_principal_id
WHERE p.class = 100 AND p.state IN ('G', 'W') AND pr.name IN (%s)`

func (sqlServer) inspectServer(ctx context.Context, q querier, req serverRequest) (_ ServerState, returnErr error) {
	var state ServerState
	names := sqlServerNames(req.Names)
	in, args := placeholders(1, len(names)), anys(names)
	var err error
	if state.Principals, err = queryStrings(ctx, q, `SELECT CASE WHEN name = 'public' THEN 'PUBLIC' ELSE name END FROM sys.server_principals WHERE name IN (`+in+`)`, args...); err != nil {
		return state, fmt.Errorf("security: list server principals: %w", err)
	}
	if state.Roles, err = sqlServerRoles(ctx, q, fmt.Sprintf(sqlServerServerRolesQuery, in), args...); err != nil {
		return state, err
	}
	if state.Grants, err = queryGrants(ctx, q, fmt.Sprintf(sqlServerServerGrantsQuery, in), args...); err != nil {
		return state, err
	}
	databaseState := State{Roles: state.Roles, Grants: state.Grants}.normalized()
	state.Roles, state.Grants = databaseState.Roles, databaseState.Grants
	rows, err := q.QueryContext(ctx, fmt.Sprintf(sqlServerLoginsQuery, in), args...)
	if err != nil {
		return state, fmt.Errorf("security: read logins: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	for rows.Next() {
		var login LoginState
		var hash []byte
		if err := rows.Scan(&login.Name, &login.Disabled, &login.DefaultDatabase, &hash); err != nil {
			return state, fmt.Errorf("security: read logins: %w", err)
		}
		if declared, ok := req.Hashes[login.Name]; ok {
			login.Password = comparePassword(declared, hash)
		}
		state.Logins = append(state.Logins, login)
	}
	return state, rows.Err()
}

func comparePassword(declared string, live []byte) string {
	switch {
	case len(live) == 0:
		return passwordUnreadable
	case strings.EqualFold(strings.TrimPrefix(declared, "0x"), hex.EncodeToString(live)):
		return passwordMatches
	}
	return passwordDiffers
}

func (sqlServer) databases(ctx context.Context, q querier) (_ []liveDatabase, returnErr error) {
	rows, err := q.QueryContext(ctx, `
SELECT name, CASE
    WHEN state_desc <> 'ONLINE' THEN LOWER(state_desc)
    WHEN is_read_only = 1 THEN 'read-only'
    WHEN COALESCE(HAS_DBACCESS(name), 0) = 0 THEN 'not accessible to this login'
    ELSE '' END
FROM sys.databases ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("security: list databases: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	var out []liveDatabase
	for rows.Next() {
		var database liveDatabase
		if err := rows.Scan(&database.Name, &database.Reason); err != nil {
			return nil, fmt.Errorf("security: list databases: %w", err)
		}
		out = append(out, database)
	}
	return out, rows.Err()
}

func sqlServerNames(grantees []string) []string {
	names := slices.Clone(grantees)
	for i, name := range names {
		if name == Public {
			names[i] = sqlServerPublic
		}
	}
	return names
}

// userLogins are the logins the spec's users map to.
func (s Spec) userLogins() []string {
	seen := map[string]bool{}
	for _, u := range s.Users {
		if u.Login != "" {
			seen[u.Login] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}
