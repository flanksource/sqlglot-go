// Package security plans and applies the roles and permissions a migration
// bundle declares, for PostgreSQL and SQL Server, and on SQL Server its logins,
// users and server permissions, across the databases a block selects.
//
// A role or permission declared without `partial` is complete: what it does
// not declare is removed. A non-partial role loses the memberships and the
// grants in scope it does not declare; a non-partial permission loses the
// privileges on its target it does not declare. A partial declaration only adds.
package security

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

const (
	// Public is the grantee every role belongs to.
	Public = "PUBLIC"
	// All stands for every privilege of a target kind.
	All = "ALL"
	// Star names every object of a kind in a schema, as in `table:public.*`.
	Star = "*"
)

// Target kinds. A default target holds the default privileges of the objects
// the migrating role creates in a schema later.
const (
	KindServer           = "server"
	KindDatabase         = "database"
	KindSchema           = "schema"
	KindTable            = "table"
	KindColumn           = "column"
	KindSequence         = "sequence"
	KindDefaultTables    = "default-tables"
	KindDefaultSequences = "default-sequences"
)

// Role is a declared role. Attributes, ConnLimit and Comment hold only what
// the block sets: a complete role resets the rest to the defaults, a partial
// role leaves them alone.
type Role struct {
	Name       string          `json:"name"`
	External   bool            `json:"external,omitempty"`
	Partial    bool            `json:"partial,omitempty"`
	Attributes map[string]bool `json:"attributes,omitempty"`
	ConnLimit  *int64          `json:"connLimit,omitempty"`
	Comment    *string         `json:"comment,omitempty"`
	MemberOf   []string        `json:"memberOf,omitempty"`
	// Databases select the databases to hold the role; none is the target.
	Databases []string `json:"databases,omitempty"`
}

// Permission grants Privileges on Target to Grantee. Default extends a star
// target to the objects created later.
type Permission struct {
	Grantee    string   `json:"grantee"`
	Target     string   `json:"target"`
	Privileges []string `json:"privileges"`
	Grantable  bool     `json:"grantable,omitempty"`
	Partial    bool     `json:"partial,omitempty"`
	Default    bool     `json:"default,omitempty"`
	// Databases select the databases to grant in; none is the grantee's own.
	Databases []string `json:"databases,omitempty"`
}

// Spec is everything a bundle declares about security.
type Spec struct {
	Logins      []Login      `json:"logins,omitempty"`
	Users       []User       `json:"users,omitempty"`
	Roles       []Role       `json:"roles,omitempty"`
	Permissions []Permission `json:"permissions,omitempty"`
}

// Empty reports whether the bundle declares no security at all.
func (s Spec) Empty() bool {
	return len(s.Logins)+len(s.Users)+len(s.Roles)+len(s.Permissions) == 0
}

// Target is a parsed permission target.
type Target struct {
	Kind, Schema, Object, Column string
}

// ParseTarget reads a target reference such as `table:public.orders`.
func ParseTarget(value string) (Target, error) {
	if value == KindDatabase || value == KindServer {
		return Target{Kind: value}, nil
	}
	kind, rest, ok := strings.Cut(value, ":")
	if !ok {
		return Target{}, fmt.Errorf("unsupported permission target %q", value)
	}
	t := Target{Kind: kind}
	names := strings.Split(rest, ".")
	want := map[string]int{KindSchema: 1, KindDefaultTables: 1, KindDefaultSequences: 1, KindTable: 2, KindSequence: 2, KindColumn: 3}[kind]
	if want == 0 {
		return t, fmt.Errorf("unsupported permission target kind %q", kind)
	}
	if len(names) != want || slices.Contains(names, "") {
		return t, fmt.Errorf("invalid %s permission target %q", kind, value)
	}
	t.Schema = names[0]
	if want > 1 {
		t.Object = names[1]
	}
	if want > 2 {
		t.Column = names[2]
	}
	if t.Schema == Star || t.Column == Star || (t.Object == Star && kind == KindColumn) {
		return t, fmt.Errorf("permission target %q: only a table or sequence name can be %q", value, Star)
	}
	return t, nil
}

// String is the reference form ParseTarget reads.
func (t Target) String() string {
	switch t.Kind {
	case KindDatabase, KindServer:
		return t.Kind
	case KindSchema, KindDefaultTables, KindDefaultSequences:
		return t.Kind + ":" + t.Schema
	case KindColumn:
		return t.Kind + ":" + t.Schema + "." + t.Object + "." + t.Column
	}
	return t.Kind + ":" + t.Schema + "." + t.Object
}

// IsStar reports whether the target names every table or sequence of a schema.
func (t Target) IsStar() bool { return t.Object == Star }

// privilegeKind is the kind whose privilege catalog applies to the target.
func (t Target) privilegeKind() string {
	switch t.Kind {
	case KindDefaultTables:
		return KindTable
	case KindDefaultSequences:
		return KindSequence
	}
	return t.Kind
}

// WithSchema moves every target in schema from onto schema to.
func (s Spec) WithSchema(from, to string) Spec {
	out := s
	out.Permissions = make([]Permission, len(s.Permissions))
	for i, p := range s.Permissions {
		p.Privileges = append([]string(nil), p.Privileges...)
		if t, err := ParseTarget(p.Target); err == nil && t.Schema != "" && t.Schema == from {
			t.Schema = to
			p.Target = t.String()
		}
		out.Permissions[i] = p
	}
	return out
}

// grantees are the grantees the spec names, and the roles and users it manages, sorted.
func (s Spec) grantees() []string {
	seen := map[string]bool{}
	for _, r := range s.Roles {
		seen[r.Name] = true
	}
	for _, u := range s.Users {
		seen[u.Name] = true
	}
	for _, p := range s.Permissions {
		seen[p.Grantee] = true
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
