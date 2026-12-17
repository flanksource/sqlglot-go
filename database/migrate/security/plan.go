package security

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

// PlanRequest is everything a security plan is derived from: the plan is a
// pure function of it, so a saved artifact can be re-planned and checked.
type PlanRequest struct {
	Dialect  string  `json:"dialect"`
	Schema   string  `json:"schema"`
	Spec     Spec    `json:"spec"`
	Declared Objects `json:"declared"`
	Baseline State   `json:"baseline"`
	// Server and Databases are the live server and the selected databases other
	// than the target, for a spec that reaches beyond it.
	Server    *ServerState `json:"server,omitempty"`
	Databases []State      `json:"databases,omitempty"`
}

// desiredGrant is the privileges one grantee should hold on one concrete target.
type desiredGrant struct {
	Grantee    string
	Target     Target
	Privileges map[string]bool
	Grantable  bool
	// Partial is true when every block naming the pair is partial.
	Partial bool
}

func (g desiredGrant) key() string { return g.Grantee + "\x00" + g.Target.String() }

// planActions derives the actions that bring the baselines to the spec: the
// server first, whose logins the users need, then each database.
func planActions(d Dialect, req PlanRequest) ([]action, error) {
	if err := req.Spec.validateServer(); err != nil {
		return nil, err
	}
	var out []action
	if req.Spec.usesServer() {
		if _, ok := d.(serverDialect); !ok {
			return nil, errNoServer(d)
		}
		if req.Server == nil {
			return nil, fmt.Errorf("security: the request has no server state")
		}
		actions, err := serverActions(d, req)
		if err != nil {
			return nil, err
		}
		out = append(out, actions...)
	}
	for i, state := range slices.Concat([]State{req.Baseline}, req.Databases) {
		target := i == 0
		scoped := req
		scoped.Baseline = state
		var err error
		if scoped.Spec, err = req.Spec.forDatabase(state.Database, target); err != nil {
			return nil, err
		}
		scoped.Spec.Logins = req.Spec.Logins
		if !target {
			scoped.Declared = Objects{}
		}
		actions, err := databaseActions(d, scoped)
		if err != nil {
			if target {
				return nil, err
			}
			return nil, fmt.Errorf("database %q: %w", state.Database, err)
		}
		if !target {
			for i := range actions {
				actions[i].Database = state.Database
			}
		}
		out = append(out, actions...)
	}
	return out, nil
}

// databaseActions derives the actions of one database.
func databaseActions(d Dialect, req PlanRequest) ([]action, error) {
	roles := map[string]Role{}
	for _, r := range req.Spec.Roles {
		if _, dup := roles[r.Name]; dup {
			return nil, fmt.Errorf("duplicate role %q", r.Name)
		}
		if err := d.validateRole(r); err != nil {
			return nil, err
		}
		if live, ok := req.Baseline.role(r.Name); ok && live.User {
			return nil, fmt.Errorf("role %q is a user in the database", r.Name)
		}
		roles[r.Name] = r
	}
	actions := roleActions(req.Baseline, roles, d.roleAttributes())
	users, err := userActions(req)
	if err != nil {
		return nil, err
	}
	actions = append(actions, users...)
	// Users hold memberships and grants as roles do.
	for _, u := range req.Spec.Users {
		roles[u.Name] = Role{Name: u.Name, External: u.External, Partial: u.Partial, MemberOf: u.MemberOf}
	}
	desired, err := desiredGrants(d, req)
	if err != nil {
		return nil, err
	}
	if err := requirePrincipals(req, roles, desired); err != nil {
		return nil, err
	}
	actions = append(actions, membershipActions(req.Baseline, roles)...)
	grants, err := grantActions(req.Baseline, roles, desired)
	return append(actions, grants...), err
}

// desiredGrants expands star targets and groups the permissions by grantee and target.
func desiredGrants(d Dialect, req PlanRequest) ([]desiredGrant, error) {
	grouped := map[string]*desiredGrant{}
	var order []string
	add := func(p Permission, target Target, privileges []string) {
		g := desiredGrant{Grantee: p.Grantee, Target: target}
		key := g.key()
		current, ok := grouped[key]
		if !ok {
			current = &desiredGrant{Grantee: p.Grantee, Target: target, Privileges: map[string]bool{}, Partial: true}
			grouped[key] = current
			order = append(order, key)
		}
		for _, privilege := range privileges {
			current.Privileges[privilege] = true
		}
		current.Grantable = current.Grantable || p.Grantable
		current.Partial = current.Partial && p.Partial
	}
	for _, p := range req.Spec.Permissions {
		targets, privileges, err := expandPermission(d, req, p)
		if err != nil {
			return nil, err
		}
		for _, target := range targets {
			add(p, target, privileges)
		}
	}
	sort.Strings(order)
	out := make([]desiredGrant, len(order))
	for i, key := range order {
		out[i] = *grouped[key]
	}
	return out, nil
}

// expandPermission validates a permission and returns its concrete targets
// and privileges, with ALL expanded.
func expandPermission(d Dialect, req PlanRequest, p Permission) ([]Target, []string, error) {
	if p.Grantee == "" {
		return nil, nil, fmt.Errorf("permission for %s has no grantee", p.Target)
	}
	t, err := ParseTarget(p.Target)
	if err != nil {
		return nil, nil, err
	}
	if t.Kind == KindDefaultTables || t.Kind == KindDefaultSequences {
		return nil, nil, fmt.Errorf("permission target %q: declare default privileges with `default = true` on a %q target", p.Target, Star)
	}
	if t.Schema != "" && t.Schema != req.Schema {
		return nil, nil, fmt.Errorf("permission target %q is outside the migrated schema %q", p.Target, req.Schema)
	}
	if p.Default && !t.IsStar() {
		return nil, nil, fmt.Errorf("permission target %q: `default` requires a %q table or sequence target", p.Target, Star)
	}
	catalog, ok := d.catalog(req.Baseline, t.privilegeKind())
	if !ok {
		return nil, nil, fmt.Errorf("%s cannot grant on %s targets (%s)", d.Name(), t.Kind, p.Target)
	}
	privileges, err := expandPrivileges(catalog, p)
	if err != nil {
		return nil, nil, err
	}
	if !t.IsStar() {
		if len(p.Databases) > 0 || len(req.Databases) > 0 {
			if err := requireTable(req, t); err != nil {
				return nil, nil, err
			}
		}
		return []Target{t}, privileges, nil
	}
	if p.Default && d.defaultOnSchema() {
		return []Target{{Kind: KindSchema, Schema: t.Schema}}, privileges, nil
	}
	names := slices.Concat(req.Baseline.Tables, req.Declared.Tables)
	if t.Kind == KindSequence {
		names = slices.Concat(req.Baseline.Sequences, req.Declared.Sequences)
	}
	slices.Sort(names)
	var targets []Target
	for _, name := range slices.Compact(names) {
		targets = append(targets, Target{Kind: t.Kind, Schema: t.Schema, Object: name})
	}
	if p.Default {
		kind := KindDefaultTables
		if t.Kind == KindSequence {
			kind = KindDefaultSequences
		}
		targets = append(targets, Target{Kind: kind, Schema: t.Schema})
	}
	return targets, privileges, nil
}

// requireTable refuses a grant on a table one of several databases lacks: the
// bundle creates its tables in the target only.
func requireTable(req PlanRequest, t Target) error {
	if t.Kind != KindTable && t.Kind != KindColumn {
		return nil
	}
	same := func(name string) bool { return strings.EqualFold(name, t.Object) }
	if !slices.ContainsFunc(req.Baseline.Tables, same) && !slices.ContainsFunc(req.Declared.Tables, same) {
		return fmt.Errorf("permission target %q does not exist", t)
	}
	return nil
}

func expandPrivileges(catalog privileges, p Permission) ([]string, error) {
	if len(p.Privileges) == 0 {
		return nil, fmt.Errorf("permission for %s on %s has no privileges", p.Grantee, p.Target)
	}
	var out []string
	for _, privilege := range p.Privileges {
		privilege = strings.ToUpper(strings.Join(strings.Fields(privilege), " "))
		switch {
		case (privilege == All || privilege == Star) && len(catalog.All) == 0:
			return nil, fmt.Errorf("privilege %q is not valid for %s: name each privilege", privilege, p.Target)
		case privilege == All || privilege == Star:
			out = append(out, catalog.All...)
		case slices.Contains(catalog.Allowed, privilege):
			out = append(out, privilege)
		default:
			return nil, fmt.Errorf("privilege %q is not valid for %s (allowed: %s)", privilege, p.Target, strings.Join(catalog.Allowed, ", "))
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// requirePrincipals refuses a grant to, or a membership in, a principal that
// neither exists nor is created by the plan, and an external role that does not exist.
func requirePrincipals(req PlanRequest, roles map[string]Role, desired []desiredGrant) error {
	exists := func(name string) bool { return slices.Contains(req.Baseline.Principals, name) }
	for _, name := range slices.Sorted(maps.Keys(roles)) {
		r := roles[name]
		if r.External && !exists(name) {
			return fmt.Errorf("external role %q does not exist", name)
		}
		for _, parent := range r.MemberOf {
			if _, declared := roles[parent]; !declared {
				return fmt.Errorf("role %q is a member of %q, which is not a declared role", name, parent)
			}
		}
	}
	for _, g := range desired {
		if _, declared := roles[g.Grantee]; !declared && g.Grantee != Public && !exists(g.Grantee) {
			return fmt.Errorf("grantee %q of %s neither exists nor is a declared role", g.Grantee, g.Target)
		}
	}
	return nil
}

// roleActions creates the missing roles and sets the attributes and comments
// that differ. A complete role takes the defaults for what it does not set.
func roleActions(baseline State, roles map[string]Role, withAttributes bool) []action {
	var out []action
	for _, name := range slices.Sorted(maps.Keys(roles)) {
		r := roles[name]
		if r.External {
			continue
		}
		live, exists := baseline.role(name)
		if !exists {
			out = append(out, action{Kind: createRole, Role: name})
			live = RoleState{Name: name, Attributes: defaultAttributes(), ConnLimit: -1}
		}
		if !withAttributes {
			continue
		}
		attributes, connLimit, comment := r.Attributes, r.ConnLimit, r.Comment
		if !r.Partial {
			attributes = defaultAttributes()
			maps.Copy(attributes, r.Attributes)
			if connLimit == nil {
				connLimit = new(int64)
				*connLimit = -1
			}
		}
		changed := map[string]bool{}
		for attribute, value := range attributes {
			if live.Attributes[attribute] != value {
				changed[attribute] = value
			}
		}
		var limit *int64
		if connLimit != nil && *connLimit != live.ConnLimit {
			limit = connLimit
		}
		if len(changed) > 0 || limit != nil {
			out = append(out, action{Kind: alterRole, Role: name, Attributes: changed, ConnLimit: limit})
		}
		if (!r.Partial || comment != nil) && !sameComment(comment, live.Comment) {
			out = append(out, action{Kind: commentRole, Role: name, Comment: comment})
		}
	}
	return out
}

func sameComment(a, b *string) bool {
	if a == nil || b == nil {
		return (a == nil || *a == "") && (b == nil || *b == "")
	}
	return *a == *b
}

// membershipActions adds the declared memberships and drops the undeclared
// ones of the complete roles.
func membershipActions(baseline State, roles map[string]Role) []action {
	var adds, drops []action
	for _, name := range slices.Sorted(maps.Keys(roles)) {
		r := roles[name]
		if r.External {
			continue
		}
		live, _ := baseline.role(name)
		for _, parent := range slices.Sorted(slices.Values(r.MemberOf)) {
			if !slices.Contains(live.MemberOf, parent) {
				adds = append(adds, action{Kind: addMember, Role: name, Parent: parent})
			}
		}
		if r.Partial {
			continue
		}
		for _, parent := range live.MemberOf {
			if !slices.Contains(r.MemberOf, parent) {
				drops = append(drops, action{Kind: dropMember, Role: name, Parent: parent})
			}
		}
	}
	return append(adds, drops...)
}

// grantActions grants what is missing, then revokes what a complete
// permission or role does not declare.
func grantActions(baseline State, roles map[string]Role, desired []desiredGrant) ([]action, error) {
	live := map[string]map[string]bool{}
	for _, g := range baseline.Grants {
		key := g.Grantee + "\x00" + g.Target
		if live[key] == nil {
			live[key] = map[string]bool{}
		}
		live[key][g.Privilege] = g.Grantable
	}
	var grants, revokes []action
	wanted := map[string]bool{}
	for _, g := range desired {
		wanted[g.key()] = true
		current := live[g.key()]
		for _, privilege := range slices.Sorted(maps.Keys(g.Privileges)) {
			grantable, held := current[privilege]
			switch {
			case !held || g.Grantable && !grantable:
				grants = append(grants, action{Kind: grant, Grantee: g.Grantee, Target: g.Target, Privileges: []string{privilege}, Grantable: g.Grantable})
			case !g.Grantable && grantable && !g.Partial:
				revokes = append(revokes, action{Kind: revokeGrantOption, Grantee: g.Grantee, Target: g.Target, Privileges: []string{privilege}, Grantable: true})
			}
		}
		if g.Partial {
			continue
		}
		for _, privilege := range slices.Sorted(maps.Keys(current)) {
			if !g.Privileges[privilege] && !implied(baseline, Grant{Grantee: g.Grantee, Target: g.Target.String(), Privilege: privilege}) {
				revokes = append(revokes, action{Kind: revoke, Grantee: g.Grantee, Target: g.Target, Privileges: []string{privilege}, Grantable: current[privilege]})
			}
		}
	}
	for _, g := range baseline.Grants {
		r, managed := roles[g.Grantee]
		if !managed || r.External || r.Partial || wanted[g.Grantee+"\x00"+g.Target] || implied(baseline, g) {
			continue
		}
		target, err := ParseTarget(g.Target)
		if err != nil {
			return nil, fmt.Errorf("live grant of %s: %w", g.Grantee, err)
		}
		revokes = append(revokes, action{Kind: revoke, Grantee: g.Grantee, Target: target, Privileges: []string{g.Privilege}, Grantable: g.Grantable})
	}
	return mergePrivileges(append(grants, revokes...)), nil
}

// implied reports the grants CREATE LOGIN and CREATE USER make by themselves:
// without them the principal could not connect, so they are never revoked.
func implied(baseline State, g Grant) bool {
	live, _ := baseline.role(g.Grantee)
	return g.Target == KindServer && g.Privilege == "CONNECT SQL" || g.Target == KindDatabase && g.Privilege == "CONNECT" && live.User
}

// mergePrivileges folds the privilege actions that differ only in their
// privilege into one, in the order each first appears.
func mergePrivileges(actions []action) []action {
	var out []action
	at := map[string]int{}
	for _, a := range actions {
		key := fmt.Sprintf("%d\x00%s\x00%s\x00%t", a.Kind, a.Grantee, a.Target, a.Grantable)
		if i, ok := at[key]; ok {
			out[i].Privileges = append(out[i].Privileges, a.Privileges...)
			continue
		}
		at[key] = len(out)
		out = append(out, a)
	}
	return out
}

func defaultAttributes() map[string]bool {
	return map[string]bool{
		"login": false, "inherit": true, "superuser": false, "create_db": false,
		"create_role": false, "replication": false, "bypass_rls": false,
	}
}
