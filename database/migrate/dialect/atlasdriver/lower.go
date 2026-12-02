package atlasdriver

import (
	"context"
	"fmt"
	"slices"
	"strings"

	atlas "ariga.io/atlas/sql/migrate"
	"ariga.io/atlas/sql/schema"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

const planName = "schema-planner"

// Lower plans the selected changes with the driver's offline planner and maps
// each statement to the changes it implements, one op per (change, phase).
func (p *planDiff) Lower(selection []string, rebuilds []engine.Rebuild) ([]engine.Op, error) {
	ops, err := p.lowerSelected(selection)
	if err != nil {
		return nil, err
	}
	rebuilt, err := p.lowerRebuilds(rebuilds)
	if err != nil {
		return nil, err
	}
	return append(ops, rebuilt...), nil
}

// group is the statements one planned change (or one table rebuild that
// implements several changes) contributes in one phase.
type group struct {
	ids   []string
	phase engine.Phase
	stmts []engine.Statement
	at    []int // position of each statement in the planner's output
	order int   // position of its first statement in the planner's output
}

func (p *planDiff) lowerSelected(selection []string) ([]engine.Op, error) {
	if len(selection) == 0 {
		return nil, nil
	}
	selected, err := p.set.Select(p.changes, selection)
	if err != nil {
		return nil, err
	}
	if selected, err = p.keepUnselectedDrops(selected); err != nil {
		return nil, err
	}
	objects, rest := splitObjectChanges(selected)
	plan, err := p.d.atlas.Planner.PlanChanges(context.Background(), planName, rest)
	if err != nil {
		return nil, fmt.Errorf("%s: plan schema: %w", p.d.Name(), err)
	}
	groups, err := p.groupStatements(plan.Changes, !plan.Transactional)
	if err != nil {
		return nil, err
	}
	objectGroups, err := p.objectGroups(objects)
	if err != nil {
		return nil, err
	}
	ops, err := p.opsOf(append(objectGroups, groups...))
	if err != nil {
		return nil, err
	}
	return p.withCascadedDrops(ops, selection), nil
}

// splitObjectChanges separates the modifications of schema objects (an enum
// gaining a value) from the rest: Atlas plans them without naming the change
// each statement implements, so they are planned one at a time.
func splitObjectChanges(selected []schema.Change) (objects, rest []schema.Change) {
	for _, c := range selected {
		if _, ok := c.(*schema.ModifyObject); ok {
			objects = append(objects, c)
		} else {
			rest = append(rest, c)
		}
	}
	return objects, rest
}

// objectGroups plans each object modification alone and attributes all its
// statements to it. They sort before everything else the planner emitted, so a
// value is added before a column of that type.
func (p *planDiff) objectGroups(objects []schema.Change) ([]*group, error) {
	groups := make([]*group, 0, len(objects))
	for i, c := range objects {
		plan, err := p.d.atlas.Planner.PlanChanges(context.Background(), planName, []schema.Change{c})
		if err != nil {
			return nil, fmt.Errorf("%s: plan object change: %w", p.d.Name(), err)
		}
		ids, err := p.set.Lookup(c)
		if err != nil {
			return nil, err
		}
		g := &group{ids: ids, phase: engine.PhaseAlter, order: i - len(objects)}
		for _, planned := range plan.Changes {
			g.stmts = append(g.stmts, engine.Statement{SQL: planned.Cmd, NonTransactional: !plan.Transactional})
			g.at = append(g.at, g.order)
		}
		groups = append(groups, g)
	}
	return groups, nil
}

// withCascadedDrops gives a selected drop of an index, key or check that goes
// with a dropped column of its table an op of its own with no statements: the
// database removes the member with the column, so the planner emits nothing
// for it, but the change stays accounted for.
func (p *planDiff) withCascadedDrops(ops []engine.Op, selection []string) []engine.Op {
	covered := map[string]bool{}
	columnDrops := map[migrate.Name]bool{}
	for _, op := range ops {
		covered[op.Change] = true
	}
	for _, id := range selection {
		if c, ok := p.set.Change(id); ok && c.Action == "drop" && c.Kind == "column" {
			columnDrops[c.Object] = true
		}
	}
	for _, id := range selection {
		c, ok := p.set.Change(id)
		if !ok || covered[id] || c.Action != "drop" || !columnDrops[c.Object] {
			continue
		}
		switch c.Kind {
		case "index", "primary-key", "foreign-key", "check":
			ops = append(ops, engine.Op{ID: id + "#" + string(engine.PhaseDrop), Change: id, Phase: engine.PhaseDrop, Object: c.Object})
		}
	}
	return ops
}

func (p *planDiff) groupStatements(planned []*atlas.Change, nonTransactional bool) ([]*group, error) {
	rebuilt, err := p.rebuiltTables(planned)
	if err != nil {
		return nil, err
	}
	var groups []*group
	byKey := map[string]*group{}
	var last *group
	for i, c := range planned {
		if c.Cmd == "PRAGMA foreign_keys = off" || c.Cmd == "PRAGMA foreign_keys = on" {
			continue
		}
		if len(c.Args) > 0 {
			return nil, fmt.Errorf("%s: parameterized statement %q is not supported", p.d.Name(), c.Cmd)
		}
		stmt := engine.Statement{SQL: c.Cmd, NonTransactional: nonTransactional}
		source := p.statementSource(c, rebuilt)
		if source == nil {
			if last == nil {
				return nil, fmt.Errorf("%s: statement %q has no source change", p.d.Name(), c.Cmd)
			}
			last.stmts, last.at = append(last.stmts, stmt), append(last.at, i)
			continue
		}
		ids, phase, err := p.classify(source, rebuilt)
		if err != nil {
			return nil, err
		}
		key := string(phase) + "\x00" + strings.Join(ids, "\x00")
		g, ok := byKey[key]
		if !ok {
			g = &group{ids: ids, phase: phase, order: i}
			byKey[key] = g
			groups = append(groups, g)
		}
		g.stmts, g.at = append(g.stmts, stmt), append(g.at, i)
		last = g
	}
	return groups, nil
}

// statementSource is the change a statement implements. Atlas names no change
// for the `DROP INDEX name` its SQLite planner emits for an index dropped from
// an altered table, and its PostgreSQL planner names the whole table
// modification for the `DROP INDEX` and `CREATE INDEX` of an index that is no
// constraint; either would leave the statement with no op of its own (or an op
// of a sibling change, ordered with the table's other statements), so the
// statement resolves to the index change it names.
func (p *planDiff) statementSource(c *atlas.Change, rebuilt map[string][]string) schema.Change {
	switch src := c.Source.(type) {
	case nil:
		return p.indexSource(c.Cmd, p.tableMembers())
	case *schema.ModifyTable:
		if rebuilt[src.T.Name] == nil {
			if index := p.indexSource(c.Cmd, src.Changes); index != nil {
				return index
			}
		}
	}
	return c.Source
}

// tableMembers lists the member changes of every modified table of the diff.
func (p *planDiff) tableMembers() []schema.Change {
	var out []schema.Change
	for _, c := range p.changes {
		if m, ok := c.(*schema.ModifyTable); ok {
			out = append(out, m.Changes...)
		}
	}
	return out
}

// indexSource finds, among candidates, the index change a `DROP INDEX name`
// or `CREATE [UNIQUE] INDEX name ON ...` statement (the name possibly quoted
// and schema-qualified) implements: a dropped or added index, or the drop or
// the add of a modified index, which is rebuilt as both.
func (p *planDiff) indexSource(cmd string, candidates []schema.Change) schema.Change {
	name, drops := indexStatement(cmd)
	if name == "" {
		return nil
	}
	named := func(index *schema.Index) bool {
		return name == index.Name || strings.HasSuffix(name, "."+index.Name)
	}
	for _, c := range candidates {
		switch c := c.(type) {
		case *schema.DropIndex:
			if drops && named(c.I) {
				return c
			}
		case *schema.AddIndex:
			if !drops && named(c.I) {
				return c
			}
		case *schema.ModifyIndex:
			if drops && named(c.From) {
				return &schema.DropIndex{I: c.From}
			}
			if !drops && named(c.To) {
				return &schema.AddIndex{I: c.To}
			}
		}
	}
	return nil
}

// indexStatement is the unquoted name of the index a `DROP INDEX` or
// `CREATE [UNIQUE] INDEX` statement names, and whether it drops it; the name
// is empty for any other statement.
func indexStatement(cmd string) (name string, drops bool) {
	unquote := strings.NewReplacer("`", "", `"`, "").Replace
	if rest, ok := strings.CutPrefix(cmd, "DROP INDEX "); ok {
		return unquote(rest), true
	}
	rest, ok := strings.CutPrefix(cmd, "CREATE ")
	if !ok {
		return "", false
	}
	if rest, ok = strings.CutPrefix(strings.TrimPrefix(rest, "UNIQUE "), "INDEX "); !ok {
		return "", false
	}
	name, _, _ = strings.Cut(rest, " ON ")
	return unquote(name), false
}

// rebuiltTables maps each table the planner rebuilds (a table-level change in
// the plan) to the changes the rebuild implements. Only a dialect that rebuilds
// tables has any: elsewhere a planner names the table modification as the
// source of statements that implement only some of its members.
func (p *planDiff) rebuiltTables(planned []*atlas.Change) (map[string][]string, error) {
	out := map[string][]string{}
	if p.d.backend.Changes().Rebuilds == nil {
		return out, nil
	}
	for _, c := range planned {
		if m, ok := c.Source.(*schema.ModifyTable); ok {
			ids, err := p.set.Lookup(m)
			if err != nil {
				return nil, err
			}
			out[m.T.Name] = ids
		}
	}
	return out, nil
}

// classify names the changes a statement implements and its phase. Every
// statement of a rebuilt table (creating the temporary table, copying rows,
// dropping, renaming, re-creating indexes) is one alter group, so the
// statements stay in the planner's order.
func (p *planDiff) classify(source schema.Change, rebuilt map[string][]string) ([]string, engine.Phase, error) {
	ids, err := p.set.Lookup(source)
	if err != nil {
		return nil, "", err
	}
	if table, ok := p.singleTable(ids); ok && rebuilt[table] != nil {
		return rebuilt[table], engine.PhaseAlter, nil
	}
	if len(ids) > 1 {
		return ids, engine.PhaseAlter, nil
	}
	return ids, phaseOf(source), nil
}

func (p *planDiff) singleTable(ids []string) (string, bool) {
	name := ""
	for _, id := range ids {
		c, ok := p.set.Change(id)
		if !ok || (name != "" && c.Object.Name != name) {
			return "", false
		}
		name = c.Object.Name
	}
	return name, name != ""
}

func (p *planDiff) opsOf(groups []*group) ([]engine.Op, error) {
	ops := map[string]*engine.Op{}
	order := map[string]int{}
	// runs maps each op to the changes whose statements it runs: the first op
	// of a group runs the statements of every change in the group.
	runs := map[string][]string{}
	at := map[string][]int{}
	var list []*engine.Op
	add := func(id string, phase engine.Phase, at int) (*engine.Op, error) {
		opID := id + "#" + string(phase)
		if op, ok := ops[opID]; ok {
			return op, nil
		}
		c, ok := p.set.Change(id)
		if !ok {
			return nil, fmt.Errorf("%s: planned statement maps to unknown change %s", p.d.Name(), id)
		}
		op := &engine.Op{ID: opID, Change: id, Phase: phase, Object: c.Object}
		ops[opID], order[opID], runs[opID] = op, at, []string{id}
		list = append(list, op)
		return op, nil
	}
	for _, g := range groups {
		first, err := add(g.ids[0], g.phase, g.order)
		if err != nil {
			return nil, err
		}
		first.Statements = append(first.Statements, g.stmts...)
		at[first.ID] = append(at[first.ID], g.at...)
		for _, id := range g.ids[1:] {
			if !slices.Contains(runs[first.ID], id) {
				runs[first.ID] = append(runs[first.ID], id)
			}
		}
		for _, id := range g.ids[1:] {
			if hasOp(ops, id) {
				continue
			}
			sibling, err := add(id, g.phase, g.order)
			if err != nil {
				return nil, err
			}
			sibling.Requires = []string{first.ID}
		}
	}
	for _, op := range list {
		inPlannerOrder(op.Statements, at[op.ID])
	}
	return p.finish(list, order, runs), nil
}

// inPlannerOrder orders an op's statements as the planner emitted them. An op
// runs the statements of every group whose first change is its own, and those
// groups can interleave: PostgreSQL's planner names the whole table
// modification as the source of an index's DROP INDEX and CREATE INDEX, which
// come before and after the ALTER TABLE that adds the column the index needs.
func inPlannerOrder(statements []engine.Statement, at []int) {
	positions := make([]int, len(statements))
	for i := range positions {
		positions[i] = i
	}
	slices.SortStableFunc(positions, func(a, b int) int { return at[a] - at[b] })
	sorted := make([]engine.Statement, len(statements))
	for i, position := range positions {
		sorted[i] = statements[position]
	}
	copy(statements, sorted)
}

func hasOp(ops map[string]*engine.Op, id string) bool {
	for _, phase := range []engine.Phase{engine.PhaseDrop, engine.PhaseAlter, engine.PhaseCreate} {
		if _, ok := ops[id+"#"+string(phase)]; ok {
			return true
		}
	}
	return false
}

// finish makes each op require the ops the planner placed before it that it
// depends on: those of a change one of its changes requires (the table a
// foreign key references, the column an index or key is rebuilt over), and,
// where the engine's phase sort would invert the planner's order, those on the
// same object or on a type object such as an enum. A requirement also puts
// both ops in one unit, so a unit that starts early cannot run an op before
// what it depends on. Every requirement points to an op placed earlier, so
// they form no cycle, even among tables that reference each other.
func (p *planDiff) finish(list []*engine.Op, order map[string]int, runs map[string][]string) []engine.Op {
	slices.SortStableFunc(list, func(a, b *engine.Op) int { return order[a.ID] - order[b.ID] })
	for j, later := range list {
		for _, earlier := range list[:j] {
			if p.dependsOn(later, earlier, runs) && !slices.Contains(later.Requires, earlier.ID) {
				later.Requires = append(later.Requires, earlier.ID)
			}
		}
	}
	out := make([]engine.Op, len(list))
	for i, op := range list {
		out[i] = *op
	}
	return out
}

func (p *planDiff) dependsOn(later, earlier *engine.Op, runs map[string][]string) bool {
	if phaseRank(earlier.Phase) > phaseRank(later.Phase) &&
		(earlier.Object == later.Object || p.isType(earlier.Change) || p.isType(later.Change)) {
		return true
	}
	for _, id := range runs[later.ID] {
		for _, required := range runs[earlier.ID] {
			if p.requires(id, required) {
				return true
			}
		}
	}
	return false
}

func (p *planDiff) requires(id, required string) bool {
	c, ok := p.set.Change(id)
	return ok && slices.Contains(c.Requires, required)
}

func (p *planDiff) isType(id string) bool {
	c, ok := p.set.Change(id)
	return ok && c.Kind == enumKind
}

func phaseRank(p engine.Phase) int {
	switch p {
	case engine.PhaseDrop:
		return 0
	case engine.PhaseAlter:
		return 1
	}
	return 2
}

func phaseOf(c schema.Change) engine.Phase {
	switch c.(type) {
	case *schema.DropTable, *schema.DropColumn, *schema.DropIndex, *schema.DropPrimaryKey, *schema.DropForeignKey, *schema.DropCheck,
		*schema.DropObject, *schema.DropView, *schema.DropTrigger, *schema.DropAttr:
		return engine.PhaseDrop
	case *schema.AddTable, *schema.AddColumn, *schema.AddIndex, *schema.AddPrimaryKey, *schema.AddForeignKey, *schema.AddCheck,
		*schema.AddObject, *schema.AddView, *schema.AddTrigger, *schema.AddAttr:
		return engine.PhaseCreate
	}
	return engine.PhaseAlter
}
