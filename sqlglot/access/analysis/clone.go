package analysis

import (
	"maps"
	"slices"
)

func (s *Statement) Clone() *Statement {
	copy := &Statement{Properties: maps.Clone(s.Properties)}
	if s.Result != nil {
		copy.Result = new(*s.Result)
		copy.Result.Predicates = slices.Clone(s.Result.Predicates)
		copy.Result.Projections = cloneProjections(s.Result.Projections)
	}
	for _, e := range s.Events {
		v := *e
		v.Parameters = slices.Clone(e.Parameters)
		v.Filters = cloneArgs(e.Filters)
		v.Arguments = cloneArgs(e.Arguments)
		copy.Events = append(copy.Events, &v)
	}
	return copy
}
func cloneProjections(ps []Projection) []Projection {
	out := slices.Clone(ps)
	for i := range out {
		out[i].Calls = cloneProjections(out[i].Calls)
	}
	return out
}
func cloneArgs(args []*Argument) []*Argument {
	out := slices.Clone(args)
	for i, a := range args {
		out[i] = new(cloneArg(*a))
	}
	return out
}
func cloneArg(a Argument) Argument {
	if a.Name != nil {
		a.Name = new(*a.Name)
	}
	if a.Literal != nil {
		a.Literal = new(*a.Literal)
		if a.Literal.Value != nil {
			a.Literal.Value = new(*a.Literal.Value)
		}
	}
	a.Rows = slices.Clone(a.Rows)
	for i, row := range a.Rows {
		a.Rows[i] = slices.Clone(row)
		for j, cell := range row {
			a.Rows[i][j] = cloneArg(cell)
		}
	}
	return a
}
