package csvdata

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
)

type rowFilter struct {
	predicate string
	columns   []string
}

func compileRowFilter(filter string) (rowFilter, error) {
	const query = "SELECT 1 FROM csv_source WHERE ("
	parsed, err := sqlglot.ParseOne(query+filter+")", "tsql")
	if err != nil {
		return rowFilter{}, fmt.Errorf("expected one T-SQL predicate: %w", err)
	}
	wrapper, err := sqlglot.ParseOne(query+"1 = 1)", "tsql")
	if err != nil {
		return rowFilter{}, err
	}
	where, _ := parsed.Args["where"].(*sqlglot.Expression)
	predicate := where.This()
	parsed.Set("where", nil)
	wrapper.Set("where", nil)
	if !parsed.Equal(wrapper) || predicate == nil || predicate.Class != "Paren" || predicate.This() == nil ||
		len(predicate.FindAll("Select", "Subquery", "Union", "Intersect", "Except", "Command", "Parameter", "Placeholder")) > 0 {
		return rowFilter{}, fmt.Errorf("expected one T-SQL predicate over target columns")
	}
	var result rowFilter
	for _, ref := range predicate.FindAll("Column") {
		name := strings.ToLower(ref.Name())
		if name == "" || ref.Args["table"] != nil {
			return rowFilter{}, fmt.Errorf("filter columns must be unqualified")
		}
		if !slices.Contains(result.columns, name) {
			result.columns = append(result.columns, name)
		}
	}
	result.predicate, err = sqlglot.Generate(predicate, "tsql")
	return result, err
}

func (f rowFilter) target(table string) string {
	if f.predicate == "" {
		return qualified(table)
	}
	// #nosec G202 -- The predicate was rendered from the validated T-SQL expression.
	return "(SELECT * FROM " + qualified(table) + " WHERE " + f.predicate + ")"
}

func (f rowFilter) checkColumns(records []inputRow, columns map[string]column) error {
	for _, name := range f.columns {
		col, ok := columns[name]
		if !ok {
			return fmt.Errorf("filter column %s does not exist in the target table", name)
		}
		for _, row := range records {
			if _, hasColumn := row.values[col.Name]; !row.delete && !hasColumn {
				return fmt.Errorf("%s: filter column %s is missing from the CSV", row.source, col.Name)
			}
		}
	}
	return nil
}

func (w tableWork) checkFilter(ctx context.Context, tx *sql.Tx) (returnErr error) {
	if w.filter.predicate == "" || !slices.ContainsFunc(w.rows, func(row inputRow) bool { return !row.delete }) {
		return nil
	}
	// #nosec G202 -- The predicate was rendered from the validated T-SQL expression.
	rows, err := tx.QueryContext(ctx, "SELECT "+recordID+" FROM "+staging+" WHERE CASE WHEN "+w.filter.predicate+" THEN 1 ELSE 0 END=0 ORDER BY "+recordID)
	if err != nil {
		return fmt.Errorf("%s: evaluate the table filter on staged rows: %s", w.meta.Name, databaseError(err))
	}
	defer closeRows(rows, &returnErr)
	for rows.Next() {
		var record int
		if err := rows.Scan(&record); err != nil {
			return err
		}
		if row := w.rows[record-1]; !row.delete {
			return fmt.Errorf("%s: row is outside the table filter", row.source)
		}
	}
	return rows.Err()
}
