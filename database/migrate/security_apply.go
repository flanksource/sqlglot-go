package migrate

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/flanksource/commons/logger"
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
		for _, warning := range artifact.Warnings {
			logger.GetLogger("migrate").Warnf("%s", warning)
		}
		_, err = security.Apply(ctx, db, artifact, security.ApplyOptions{LockTimeout: lockTimeout, PasswordGenerated: func(file security.PasswordFile) {
			logger.GetLogger("migrate").Infof("generated the password of login %q in %s", file.Login, file.Path)
		}})
		return err
	})
	if err != nil {
		return fmt.Errorf("reconcile database security: %w", err)
	}
	return nil
}
