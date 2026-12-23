package postgres

import (
	"context"
	"fmt"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

// Only the named view can be dropped here. RESTRICT stops the transaction
// if the new output would require another, unreviewed dependent rebuild.
func applyPendingView(ctx context.Context, q engine.Querier, d migrate.Definition, ddl string) error {
	name := atlasdriver.NameString(d.Name)
	old, err := readView(ctx, q, name)
	if err != nil {
		return err
	}
	var want storedView
	err = withScratch(ctx, q, func(tx engine.Querier) error {
		var err error
		want, err = bindQuery(ctx, tx, &d, map[migrate.Name]bool{})
		return err
	})
	if err != nil {
		return fmt.Errorf("deferred validation of view %s: %w", name, err)
	}
	changed, rebuild := compareView(old, want, d.View.Comment)
	if !changed {
		return nil
	}
	if !rebuild {
		_, err = q.ExecContext(ctx, ddl)
		return err
	}
	if len(d.View.Binding.Fallback) == 0 {
		return fmt.Errorf("view %s needs an unreviewed rebuild; plan again", name)
	}
	if _, err = q.ExecContext(ctx, "DROP VIEW "+name+" RESTRICT"); err != nil {
		return fmt.Errorf("cannot rebuild view %s without dropping dependents not approved in preview: %w", name, err)
	}
	for _, stmt := range append([]string{viewSQL(d, "CREATE VIEW ")}, d.View.Binding.Fallback...) {
		if _, err = q.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
