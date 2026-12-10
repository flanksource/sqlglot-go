package migrate

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/flanksource/sqlglot-go/database/migrate/security"
)

// applySecurity plans the bundle's roles and permissions against the live
// database, after its schema step and scripts, and applies the plan.
func applySecurity(ctx context.Context, db *sql.DB, req security.PlanRequest) error {
	if req.Spec.Empty() {
		return nil
	}
	err := retryOnLockContention(ctx, "reconcile database security", func() error {
		artifact, err := security.PlanLive(ctx, db, req)
		if err != nil {
			return err
		}
		return security.Apply(ctx, db, artifact, security.ApplyOptions{LockTimeout: lockTimeout})
	})
	if err != nil {
		return fmt.Errorf("reconcile database security: %w", err)
	}
	return nil
}
