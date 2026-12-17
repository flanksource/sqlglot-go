package security

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// systemDatabases are matched only by their own name, never by a glob.
var systemDatabases = []string{"master", "model", "msdb", "tempdb", "rdsadmin"}

// DatabaseStatus is a matched database the plan leaves out, and why.
type DatabaseStatus struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// matchDatabase reports whether patterns select name, ignoring case. A pattern
// is a glob (`*`, `?`, `[a-z]`); `!` excludes and wins over any other match. A
// list of exclusions alone selects everything else.
func matchDatabase(name string, patterns []string) (bool, error) {
	name = strings.ToLower(name)
	selected, onlyExclusions, exact := false, true, false
	for _, pattern := range patterns {
		glob, excluded := strings.CutPrefix(strings.ToLower(pattern), "!")
		matched, err := path.Match(glob, name)
		if err != nil || glob == "" {
			return false, fmt.Errorf("invalid database pattern %q", pattern)
		}
		matched = matched || glob == name
		if excluded {
			if matched {
				return false, nil
			}
			continue
		}
		onlyExclusions = false
		selected = selected || matched
		exact = exact || glob == name
	}
	if slices.Contains(systemDatabases, name) {
		return exact, nil
	}
	return selected || onlyExclusions, nil
}

// databasePatterns are the distinct `databases` lists the blocks declare.
func (s Spec) databasePatterns() [][]string {
	var out [][]string
	add := func(patterns []string) {
		if len(patterns) > 0 && !slices.ContainsFunc(out, func(have []string) bool { return slices.Equal(have, patterns) }) {
			out = append(out, patterns)
		}
	}
	for _, r := range s.Roles {
		add(r.Databases)
	}
	for _, u := range s.Users {
		add(u.Databases)
	}
	for _, p := range s.Permissions {
		add(p.Databases)
	}
	return out
}

// liveDatabase is a database of the server; Reason is empty when it can be changed.
type liveDatabase = DatabaseStatus

// selectDatabases returns the databases other than target the spec's patterns
// select, and the ones it has to leave out. A list that selects nothing, or
// names a database that cannot be changed, is an error.
func (s Spec) selectDatabases(target string, live []liveDatabase) (names []string, unavailable []DatabaseStatus, err error) {
	for _, patterns := range s.databasePatterns() {
		found := false
		for _, database := range live {
			matched, err := matchDatabase(database.Name, patterns)
			if err != nil {
				return nil, nil, err
			}
			switch {
			case !matched:
			case database.Reason == "":
				found = true
				if database.Name != target && !slices.Contains(names, database.Name) {
					names = append(names, database.Name)
				}
			case slices.ContainsFunc(patterns, func(p string) bool { return strings.EqualFold(p, database.Name) }):
				return nil, nil, fmt.Errorf("database %q is %s", database.Name, database.Reason)
			case !slices.Contains(unavailable, database):
				unavailable = append(unavailable, database)
			}
		}
		if !found {
			return nil, nil, fmt.Errorf("databases %q match no database that can be changed", patterns)
		}
	}
	slices.Sort(names)
	slices.SortFunc(unavailable, func(a, b DatabaseStatus) int { return strings.Compare(a.Name, b.Name) })
	return names, unavailable, nil
}

// forDatabase is what the spec declares in one database. A block without
// `databases` belongs to the target, except that a permission follows its
// declared grantee and an external role, which the plan never changes, goes
// wherever a block names it.
func (s Spec) forDatabase(name string, target bool) (Spec, error) {
	anywhere := len(s.databasePatterns()) > 0
	covers := func(patterns []string) (bool, error) {
		if len(patterns) == 0 {
			return target, nil
		}
		return matchDatabase(name, patterns)
	}
	var out Spec
	granteeDatabases := map[string][]string{}
	named := map[string]bool{}
	for _, u := range s.Users {
		granteeDatabases[u.Name] = u.Databases
		in, err := covers(u.Databases)
		if err != nil {
			return Spec{}, err
		}
		if in {
			out.Users = append(out.Users, u)
			for _, parent := range u.MemberOf {
				named[parent] = true
			}
		}
	}
	included := map[string]bool{}
	for _, r := range s.Roles {
		granteeDatabases[r.Name] = r.Databases
		in, err := covers(r.Databases)
		if err != nil {
			return Spec{}, err
		}
		if r.External && len(r.Databases) == 0 && anywhere {
			in = false
		}
		included[r.Name] = in
		if in {
			for _, parent := range r.MemberOf {
				named[parent] = true
			}
		}
	}
	for _, p := range s.Permissions {
		if p.Target == KindServer {
			continue
		}
		patterns := p.Databases
		if len(patterns) == 0 {
			patterns = granteeDatabases[p.Grantee]
		}
		in, err := covers(patterns)
		if err != nil {
			return Spec{}, err
		}
		if in {
			out.Permissions = append(out.Permissions, p)
			named[p.Grantee] = true
		}
	}
	for _, r := range s.Roles {
		if included[r.Name] || r.External && len(r.Databases) == 0 && named[r.Name] {
			out.Roles = append(out.Roles, r)
		}
	}
	return out, nil
}
