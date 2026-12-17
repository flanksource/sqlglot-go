package security

import (
	"reflect"
	"slices"
	"sort"
)

// State is the live security of one schema and its database, read for the
// grantees and roles a spec names.
type State struct {
	// Database is the current database's name; Version the server version
	// (PostgreSQL's server_version_num).
	Database string `json:"database,omitempty"`
	Version  int    `json:"version,omitempty"`
	// Tables (views included) and Sequences are the schema's objects.
	Tables    []string `json:"tables,omitempty"`
	Sequences []string `json:"sequences,omitempty"`
	// Principals are the named grantees and roles that exist.
	Principals []string    `json:"principals,omitempty"`
	Roles      []RoleState `json:"roles,omitempty"`
	// Grants are the named grantees' grants in scope. An owner's implicit
	// privileges on its own objects are not grants.
	Grants []Grant `json:"grants,omitempty"`
}

// RoleState is a live role, or a user with the login it maps to.
type RoleState struct {
	Name       string          `json:"name"`
	Attributes map[string]bool `json:"attributes,omitempty"`
	ConnLimit  int64           `json:"connLimit,omitempty"`
	Comment    *string         `json:"comment,omitempty"`
	MemberOf   []string        `json:"memberOf,omitempty"`
	User       bool            `json:"user,omitempty"`
	Login      string          `json:"login,omitempty"`
}

// Grant is one live privilege.
type Grant struct {
	Grantee   string `json:"grantee"`
	Target    string `json:"target"`
	Privilege string `json:"privilege"`
	Grantable bool   `json:"grantable,omitempty"`
}

// Objects are the tables and sequences a bundle declares, which a star target
// covers even before the schema step creates them.
type Objects struct {
	Tables    []string `json:"tables,omitempty"`
	Sequences []string `json:"sequences,omitempty"`
}

func (s State) role(name string) (RoleState, bool) {
	for _, r := range s.Roles {
		if r.Name == name {
			return r, true
		}
	}
	return RoleState{}, false
}

// normalized sorts every list, so two reads of the same state compare equal.
func (s State) normalized() State {
	for _, list := range [][]string{s.Tables, s.Sequences, s.Principals} {
		sort.Strings(list)
	}
	for i := range s.Roles {
		sort.Strings(s.Roles[i].MemberOf)
	}
	sort.Slice(s.Roles, func(i, j int) bool { return s.Roles[i].Name < s.Roles[j].Name })
	sort.Slice(s.Grants, func(i, j int) bool { return grantKey(s.Grants[i]) < grantKey(s.Grants[j]) })
	return s
}

func grantKey(g Grant) string { return g.Grantee + "\x00" + g.Target + "\x00" + g.Privilege }

// requestDrifted reports whether anything fresh read differs from the plan's baselines.
func requestDrifted(planned, fresh PlanRequest) bool {
	if drifted(planned.Baseline, fresh.Baseline) || !reflect.DeepEqual(planned.Server, fresh.Server) || len(planned.Databases) != len(fresh.Databases) {
		return true
	}
	for i, state := range planned.Databases {
		if drifted(state, fresh.Databases[i]) {
			return true
		}
	}
	return false
}

// drifted reports whether the security fresh reads differs from baseline. The
// objects the schema step created since baseline was read are left out, so
// grants a default privilege gave them are no drift.
func drifted(baseline, fresh State) bool {
	known := map[string]bool{}
	for _, t := range baseline.Tables {
		known[KindTable+":"+t] = true
	}
	for _, q := range baseline.Sequences {
		known[KindSequence+":"+q] = true
	}
	var grants []Grant
	for _, g := range fresh.Grants {
		t, err := ParseTarget(g.Target)
		if err != nil {
			return true
		}
		kind := t.Kind
		if kind == KindColumn {
			kind = KindTable
		}
		if (kind == KindTable || kind == KindSequence) && !known[kind+":"+t.Object] {
			continue
		}
		grants = append(grants, g)
	}
	return baseline.Database != fresh.Database || baseline.Version != fresh.Version ||
		!slices.Equal(baseline.Principals, fresh.Principals) || !reflect.DeepEqual(baseline.Roles, fresh.Roles) ||
		!reflect.DeepEqual(baseline.Grants, grants)
}
