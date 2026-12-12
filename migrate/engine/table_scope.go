package engine

import (
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/migrate"
)

// TableScopeError identifies a dependency that prevents a table-only plan.
type TableScopeError struct {
	Object migrate.Name
	Reason string
}

func (e *TableScopeError) Error() string {
	return fmt.Sprintf("%s: %s", nameLabel(e.Object), e.Reason)
}

func tableReferences(tables []migrate.Table, selected []migrate.Name) []migrate.Name {
	var references []migrate.Name
	for _, table := range tables {
		for _, key := range table.ForeignKeys {
			if !slices.Contains(selected, key.References) {
				references = append(references, key.References)
			}
		}
	}
	return canonicalNames(references)
}

func checkTableReferences(current migrate.Schema, desired []migrate.Table, references []migrate.Name) error {
	if len(references) == 0 {
		return nil
	}
	for _, table := range desired {
		for _, key := range table.ForeignKeys {
			if !slices.Contains(references, key.References) {
				continue
			}
			index := slices.IndexFunc(current.Tables, func(target migrate.Table) bool { return target.Name == key.References })
			if index < 0 {
				return &TableScopeError{Object: key.References, Reason: "the referenced table is missing on the target"}
			}
			target := current.Tables[index]
			for _, column := range key.ReferencedColumns {
				if !slices.ContainsFunc(target.Columns, func(c migrate.Column) bool { return c.Name == column }) {
					return &TableScopeError{Object: key.References, Reason: fmt.Sprintf("referenced column %s is missing on the target", column)}
				}
			}
			if !slices.ContainsFunc(target.Indexes, func(index migrate.Index) bool { return supportsForeignKey(index, key.ReferencedColumns) }) {
				return &TableScopeError{Object: key.References, Reason: fmt.Sprintf("foreign key %s requires a unique key on %s", key.Name, strings.Join(key.ReferencedColumns, ", "))}
			}
		}
	}
	return nil
}

func supportsForeignKey(index migrate.Index, columns []string) bool {
	if (!index.Unique && !index.Primary) || index.Filter != "" || len(index.Columns) != len(columns) {
		return false
	}
	for _, column := range index.Columns {
		if !slices.Contains(columns, column.Name) {
			return false
		}
	}
	return true
}

func checkTableChanges(artifact Artifact) error {
	for _, change := range artifact.Changes {
		if !slices.Contains(artifact.Scope.Objects, change.Object) {
			return &TableScopeError{Object: change.Object, Reason: "schema change would modify an excluded object"}
		}
	}
	for _, unit := range artifact.Units {
		for _, op := range unit.Ops {
			if !slices.Contains(artifact.Scope.Objects, op.Object) {
				return &TableScopeError{Object: op.Object, Reason: "schema operation would modify an excluded object"}
			}
		}
	}
	return nil
}
