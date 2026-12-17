package security

import (
	"context"
	"database/sql"
	"fmt"
)

// privileges is a target kind's privilege catalog: Allowed are the privileges
// a block may name, All the ones ALL (or "*") expands to.
type privileges struct {
	Allowed, All []string
}

// action is one change the planner wants, rendered to SQL by a dialect.
type action struct {
	Kind actionKind
	// Server marks a change to a login; Database names the database to run in
	// when it is not the target.
	Server     bool
	Database   string
	Role       string
	Parent     string
	Grantee    string
	Target     Target
	Privileges []string
	// Grantable grants WITH GRANT OPTION; on a revoke it says the live grant
	// carries the option.
	Grantable  bool
	Attributes map[string]bool
	ConnLimit  *int64
	Comment    *string
	// PasswordHash is the hash of a created or changed login.
	PasswordHash string
}

type actionKind int

const (
	createRole actionKind = iota
	alterRole
	commentRole
	addMember
	dropMember
	grant
	revoke
	revokeGrantOption
	createLogin
	setPassword
	setDefaultDatabase
	enableLogin
	disableLogin
	createUser
	mapUser
)

// destructive reports whether the action takes something away.
func (a action) destructive() bool {
	return a.Kind == dropMember || a.Kind == revoke || a.Kind == revokeGrantOption
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Dialect is how one engine reads and writes roles and grants.
type Dialect interface {
	Name() string
	// catalog is the privilege catalog of a target kind; ok is false for a
	// kind the engine cannot grant on.
	catalog(state State, kind string) (privileges, bool)
	validateRole(r Role) error
	// roleAttributes says roles carry PostgreSQL attributes and comments.
	roleAttributes() bool
	// defaultOnSchema says a star target with Default is one grant on its
	// schema, which covers the objects created later, rather than a grant on
	// each object plus default privileges.
	defaultOnSchema() bool
	inspect(ctx context.Context, q querier, req inspectRequest) (State, error)
	render(state State, a action) (string, error)
}

type inspectRequest struct {
	Schema   string
	Grantees []string
	// Database is the database to read when it is not the session's own.
	Database string
	// Logins are the logins whose users to read, whatever the users are called.
	Logins []string
}

// Lookup returns the security dialect of a migration dialect.
func Lookup(name string) (Dialect, error) {
	switch name {
	case "postgres":
		return postgres{}, nil
	case "sqlserver":
		return sqlServer{}, nil
	}
	return nil, fmt.Errorf("roles and permissions are not supported on %s", name)
}
