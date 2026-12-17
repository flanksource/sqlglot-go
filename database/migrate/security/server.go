package security

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Login is a declared server login. PasswordHash, Disabled and DefaultDatabase
// hold only what the block sets: a complete login resets the last two to their
// defaults, a partial one leaves them alone.
type Login struct {
	Name     string `json:"name"`
	External bool   `json:"external,omitempty"`
	Partial  bool   `json:"partial,omitempty"`
	// PasswordHash is the `0x...` value of a HASHED password. A plain password
	// is never accepted: the plan file would hold it. Without a hash, Apply
	// generates the password of a login it creates.
	PasswordHash    string  `json:"passwordHash,omitempty"`
	Disabled        *bool   `json:"disabled,omitempty"`
	DefaultDatabase *string `json:"defaultDatabase,omitempty"`
	// MemberOf are server roles.
	MemberOf []string `json:"memberOf,omitempty"`
}

// User is a declared database user, mapped to a login of the server.
type User struct {
	Name     string   `json:"name"`
	External bool     `json:"external,omitempty"`
	Partial  bool     `json:"partial,omitempty"`
	Login    string   `json:"login,omitempty"`
	MemberOf []string `json:"memberOf,omitempty"`
	// Databases select the databases to hold the user; none is the target.
	Databases []string `json:"databases,omitempty"`
}

// How a live login's password compares to the declared hash. The live hash
// itself is never kept: the plan file would hold it.
const (
	passwordMatches    = "matches"
	passwordDiffers    = "differs"
	passwordUnreadable = "unreadable"
)

// LoginState is a live login.
type LoginState struct {
	Name            string `json:"name"`
	Disabled        bool   `json:"disabled,omitempty"`
	DefaultDatabase string `json:"defaultDatabase,omitempty"`
	// Password is empty unless the spec declares a hash for the login.
	Password string `json:"password,omitempty"`
}

// ServerState is the live security of the server, read for the logins a spec names.
type ServerState struct {
	// Principals are the named logins and server roles that exist.
	Principals []string     `json:"principals,omitempty"`
	Logins     []LoginState `json:"logins,omitempty"`
	// Roles hold each named login's server role memberships.
	Roles  []RoleState `json:"roles,omitempty"`
	Grants []Grant     `json:"grants,omitempty"`
	// Unavailable are the matched databases the plan leaves out.
	Unavailable []DatabaseStatus `json:"unavailable,omitempty"`
}

// serverRequest names the logins and server roles to read. Hashes are the
// declared password hashes by login.
type serverRequest struct {
	Names  []string
	Hashes map[string]string
}

// serverDialect is an engine with logins, server permissions and more than one
// database behind a connection.
type serverDialect interface {
	inspectServer(ctx context.Context, q querier, req serverRequest) (ServerState, error)
	databases(ctx context.Context, q querier) ([]liveDatabase, error)
}

// usesServer reports whether the spec reaches beyond the target database.
func (s Spec) usesServer() bool {
	return len(s.Logins)+len(s.Users) > 0 || len(s.databasePatterns()) > 0 ||
		slices.ContainsFunc(s.Permissions, func(p Permission) bool { return p.Target == KindServer })
}

func (s Spec) serverRequest() serverRequest {
	req := serverRequest{Hashes: map[string]string{}}
	seen := map[string]bool{}
	for _, l := range s.Logins {
		seen[l.Name] = true
		if l.PasswordHash != "" {
			req.Hashes[l.Name] = l.PasswordHash
		}
		for _, parent := range l.MemberOf {
			seen[parent] = true
		}
	}
	for _, u := range s.Users {
		if u.Login != "" {
			seen[u.Login] = true
		}
	}
	for _, p := range s.Permissions {
		if p.Target == KindServer {
			seen[p.Grantee] = true
		}
	}
	req.Names = slices.Sorted(maps.Keys(seen))
	return req
}

// passwordHash is the binary form CREATE LOGIN ... HASHED takes: SHA-1 (0x0100) or SHA-512 (0x0200).
var passwordHash = regexp.MustCompile(`^0x0(100([0-9A-Fa-f]{2}){24}|200([0-9A-Fa-f]{2}){68})$`)

func validateLogin(l Login) error {
	switch {
	case l.Name == "" || l.Name == Public:
		return fmt.Errorf("login %q: invalid name", l.Name)
	case l.External && (l.Partial || l.PasswordHash != "" || l.Disabled != nil || l.DefaultDatabase != nil || len(l.MemberOf) > 0):
		return fmt.Errorf("login %q is external: it accepts no other attribute", l.Name)
	case l.PasswordHash != "" && !passwordHash.MatchString(l.PasswordHash):
		return fmt.Errorf("login %q: password_hash is not a SQL Server password hash (0x0200 and 68 bytes, or 0x0100 and 24)", l.Name)
	}
	return nil
}

func validateUser(u User) error {
	switch {
	case u.External && (u.Partial || u.Login != "" || len(u.MemberOf) > 0):
		return fmt.Errorf("user %q is external: it accepts only databases", u.Name)
	case !u.External && u.Login == "":
		return fmt.Errorf("user %q requires a login", u.Name)
	}
	return nil
}

// validateServer checks the logins, the users and that their names are unique.
func (s Spec) validateServer() error {
	logins, principals := map[string]bool{}, map[string]bool{}
	for _, l := range s.Logins {
		if err := validateLogin(l); err != nil {
			return err
		}
		if logins[l.Name] {
			return fmt.Errorf("duplicate login %q", l.Name)
		}
		logins[l.Name] = true
	}
	for _, r := range s.Roles {
		principals[r.Name] = true
	}
	for _, u := range s.Users {
		if err := validateUser(u); err != nil {
			return err
		}
		if principals[u.Name] {
			return fmt.Errorf("user %q is declared twice, or as a role as well", u.Name)
		}
		principals[u.Name] = true
	}
	return nil
}

// serverActions derives the login, server role and server permission changes.
func serverActions(d Dialect, req PlanRequest) ([]action, error) {
	server := *req.Server
	actions, err := loginActions(server, req.Spec.Logins)
	if err != nil {
		return nil, err
	}
	// Logins plan like roles: server roles are their external parents.
	roles := map[string]Role{}
	for _, l := range req.Spec.Logins {
		for _, parent := range l.MemberOf {
			roles[parent] = Role{Name: parent, External: true}
		}
	}
	for _, l := range req.Spec.Logins {
		roles[l.Name] = Role{Name: l.Name, External: l.External, Partial: l.Partial, MemberOf: l.MemberOf}
	}
	scoped := req
	scoped.Baseline = State{Principals: server.Principals, Roles: server.Roles, Grants: server.Grants}
	scoped.Spec = Spec{}
	for _, p := range req.Spec.Permissions {
		if p.Target == KindServer {
			scoped.Spec.Permissions = append(scoped.Spec.Permissions, p)
		}
	}
	desired, err := desiredGrants(d, scoped)
	if err != nil {
		return nil, err
	}
	if err := requirePrincipals(scoped, roles, desired); err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}
	actions = append(actions, membershipActions(scoped.Baseline, roles)...)
	grants, err := grantActions(scoped.Baseline, roles, desired)
	actions = append(actions, grants...)
	for i := range actions {
		actions[i].Server = true
	}
	return actions, err
}

func loginActions(server ServerState, logins []Login) ([]action, error) {
	var out []action
	for _, l := range slices.SortedFunc(slices.Values(logins), func(a, b Login) int { return strings.Compare(a.Name, b.Name) }) {
		i := slices.IndexFunc(server.Logins, func(live LoginState) bool { return live.Name == l.Name })
		if l.External {
			if i < 0 {
				return nil, fmt.Errorf("external login %q does not exist", l.Name)
			}
			continue
		}
		live := LoginState{DefaultDatabase: "master", Password: passwordMatches}
		if i >= 0 {
			live = server.Logins[i]
		} else {
			out = append(out, action{Kind: createLogin, Role: l.Name, PasswordHash: l.PasswordHash})
		}
		if live.Password == passwordDiffers {
			out = append(out, action{Kind: setPassword, Role: l.Name, PasswordHash: l.PasswordHash})
		}
		disabled, database := l.Disabled, l.DefaultDatabase
		if !l.Partial {
			if disabled == nil {
				disabled = new(bool)
			}
			if database == nil {
				master := "master"
				database = &master
			}
		}
		if database != nil && !strings.EqualFold(*database, live.DefaultDatabase) {
			out = append(out, action{Kind: setDefaultDatabase, Role: l.Name, Parent: *database})
		}
		if disabled != nil && *disabled != live.Disabled {
			kind := enableLogin
			if *disabled {
				kind = disableLogin
			}
			out = append(out, action{Kind: kind, Role: l.Name})
		}
	}
	return out, nil
}

// userActions creates the missing users and maps the ones whose login differs,
// as in a database restored from another server.
func userActions(req PlanRequest) ([]action, error) {
	var out []action
	state := req.Baseline
	for _, u := range slices.SortedFunc(slices.Values(req.Spec.Users), func(a, b User) int { return strings.Compare(a.Name, b.Name) }) {
		live, exists := state.role(u.Name)
		switch {
		case exists && !live.User:
			return nil, fmt.Errorf("user %q is a role in the database", u.Name)
		case u.External && !exists:
			return nil, fmt.Errorf("external user %q does not exist", u.Name)
		case u.External:
			continue
		}
		if err := requireLogin(req, u); err != nil {
			return nil, err
		}
		for _, other := range state.Roles {
			if other.User && other.Name != u.Name && other.Login == u.Login {
				return nil, fmt.Errorf("login %q is already the user %q, so it cannot be the user %q as well", u.Login, other.Name, u.Name)
			}
		}
		switch {
		case !exists:
			out = append(out, action{Kind: createUser, Role: u.Name, Parent: u.Login})
		case live.Login != u.Login:
			out = append(out, action{Kind: mapUser, Role: u.Name, Parent: u.Login})
		}
	}
	return out, nil
}

func requireLogin(req PlanRequest, u User) error {
	declared := slices.ContainsFunc(req.Spec.Logins, func(l Login) bool { return l.Name == u.Login })
	live := req.Server != nil && slices.ContainsFunc(req.Server.Logins, func(l LoginState) bool { return l.Name == u.Login })
	if !declared && !live {
		return fmt.Errorf("login %q of user %q neither exists nor is declared", u.Login, u.Name)
	}
	return nil
}

// inspectAll reads everything req.Spec names: the target database, and for a
// spec that reaches beyond it the server and the other selected databases.
func inspectAll(ctx context.Context, q querier, req PlanRequest) (PlanRequest, error) {
	d, err := Lookup(req.Dialect)
	if err != nil {
		return req, err
	}
	target, err := req.Spec.targetDatabase(ctx, q, d)
	if err != nil {
		return req, err
	}
	read := func(name string, isTarget bool) (State, error) {
		spec, err := req.Spec.forDatabase(name, isTarget)
		if err != nil {
			return State{}, err
		}
		in := inspectRequest{Schema: req.Schema, Grantees: spec.grantees(), Logins: spec.userLogins()}
		if !isTarget {
			in.Database = name
		}
		state, err := d.inspect(ctx, q, in)
		return state.normalized(), err
	}
	if req.Baseline, err = read(target, true); err != nil {
		return req, err
	}
	req.Server, req.Databases = nil, nil
	if !req.Spec.usesServer() {
		return req, nil
	}
	on, ok := d.(serverDialect)
	if !ok {
		return req, errNoServer(d)
	}
	server, err := on.inspectServer(ctx, q, req.Spec.serverRequest())
	if err != nil {
		return req, err
	}
	var names []string
	if len(req.Spec.databasePatterns()) > 0 {
		live, err := on.databases(ctx, q)
		if err != nil {
			return req, err
		}
		if names, server.Unavailable, err = req.Spec.selectDatabases(target, live); err != nil {
			return req, err
		}
	}
	req.Server = &server
	for _, name := range names {
		state, err := read(name, false)
		if err != nil {
			return req, fmt.Errorf("database %q: %w", name, err)
		}
		req.Databases = append(req.Databases, state)
	}
	return req, nil
}

// targetDatabase is the connection's database, read only when the spec selects
// databases by name.
func (s Spec) targetDatabase(ctx context.Context, q querier, d Dialect) (string, error) {
	if len(s.databasePatterns()) == 0 {
		return "", nil
	}
	if _, ok := d.(serverDialect); !ok {
		return "", errNoServer(d)
	}
	var name string
	if err := q.QueryRowContext(ctx, `SELECT DB_NAME()`).Scan(&name); err != nil {
		return "", fmt.Errorf("security: read database: %w", err)
	}
	return name, nil
}

func errNoServer(d Dialect) error {
	return fmt.Errorf("%s does not support logins, users, server permissions or databases in a security block", d.Name())
}

// warnings are what the plan cannot do or check.
func (s ServerState) warnings() []string {
	var out []string
	for _, database := range s.Unavailable {
		out = append(out, fmt.Sprintf("database %q is left out: it is %s", database.Name, database.Reason))
	}
	for _, l := range s.Logins {
		if l.Password == passwordUnreadable {
			out = append(out, fmt.Sprintf("login %q: the connection cannot read its password, so it is neither compared nor changed", l.Name))
		}
	}
	return out
}

var errDrift = errors.New("security: roles or grants changed since the plan was made: re-plan")
