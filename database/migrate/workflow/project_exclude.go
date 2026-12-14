package workflow

import (
	"fmt"
	"path"
	"strings"

	"github.com/flanksource/sqlglot-go/migrate"
)

// validateExclude checks each exclude pattern names one schema and one object,
// `schema.object`, where either part may use path.Match globs.
func validateExclude(patterns []string) error {
	for _, pattern := range patterns {
		schema, object, ok := strings.Cut(pattern, ".")
		if !ok || schema == "" || object == "" || strings.Contains(object, ".") {
			return fmt.Errorf("exclude %q must name schema.object", pattern)
		}
		for _, part := range []string{schema, object} {
			if _, err := path.Match(part, ""); err != nil {
				return fmt.Errorf("exclude %q: %w", pattern, err)
			}
		}
	}
	return nil
}

// Excludes reports whether the project's exclude patterns name a database
// object, which a comparison of the live database then never reads: it is
// neither planned nor parsed. Names compare without case, as SQL Server's do.
func (c ProjectConfig) Excludes(name migrate.Name) bool {
	for _, pattern := range c.Exclude {
		schema, object, _ := strings.Cut(strings.ToLower(pattern), ".")
		inSchema, _ := path.Match(schema, strings.ToLower(name.Schema))
		named, _ := path.Match(object, strings.ToLower(name.Name))
		if inSchema && named {
			return true
		}
	}
	return false
}
