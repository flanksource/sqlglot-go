package tablescope

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/flanksource/sqlglot-go/migrate"
)

type Candidate struct {
	Name         migrate.Name
	Phase        string
	Files, Lines int
}

type Prompt struct {
	Tables  []Candidate
	Problem string
	Schema  bool
}

type Choice struct {
	Tables []migrate.Name
	Full   bool
}

type Picker func(context.Context, Prompt) (Choice, error)

type pickerKey struct{}

func WithPicker(ctx context.Context, picker Picker) context.Context {
	return context.WithValue(ctx, pickerKey{}, picker)
}

func Enabled(ctx context.Context) bool {
	picker, _ := ctx.Value(pickerKey{}).(Picker)
	return picker != nil
}

func Pick(ctx context.Context, prompt Prompt) ([]migrate.Name, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	picker, _ := ctx.Value(pickerKey{}).(Picker)
	if picker == nil || len(prompt.Tables) == 0 {
		return nil, nil
	}
	prompt.Tables = slices.Clone(prompt.Tables)
	slices.SortFunc(prompt.Tables, func(a, b Candidate) int { return compareNames(a.Name, b.Name) })
	choice, err := picker(ctx, prompt)
	if err != nil {
		return nil, err
	}
	if choice.Full {
		if len(choice.Tables) != 0 {
			return nil, fmt.Errorf("full migration and selected tables are mutually exclusive")
		}
		return nil, nil
	}
	if len(choice.Tables) == 0 {
		return nil, fmt.Errorf("select at least one table")
	}
	names := slices.Clone(choice.Tables)
	slices.SortFunc(names, compareNames)
	for _, name := range names {
		if !slices.ContainsFunc(prompt.Tables, func(candidate Candidate) bool { return candidate.Name == name }) {
			return nil, fmt.Errorf("%s.%s is outside the migration source", name.Schema, name.Name)
		}
	}
	return slices.Compact(names), nil
}

func compareNames(a, b migrate.Name) int {
	return cmp.Or(cmp.Compare(a.Schema, b.Schema), cmp.Compare(a.Name, b.Name))
}
