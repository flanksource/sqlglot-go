package csvdata

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/sqlserver"
	"github.com/flanksource/sqlglot-go/internal/migrationprogress"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	mssql "github.com/microsoft/go-mssqldb"
)

func applyTables(ctx context.Context, db *sql.DB, request ApplyOptions, input Bundle, phase string) (_ []TablePlan, returnErr error) {
	migrationprogress.Update(ctx, "Acquiring CSV migration lock", 0, 0)
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := conn.Close(); !errors.Is(err, sql.ErrConnDone) {
			returnErr = errors.Join(returnErr, err)
		}
	}()
	session, err := (sqlserver.Dialect{}).Open(ctx, conn, engine.SessionOptions{LockTimeout: request.LockTimeout})
	if err != nil {
		return nil, errors.Join(err, discardCSVConnection(conn))
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := session.Finish(cleanup, false); err != nil {
			returnErr = errors.Join(returnErr, err, discardCSVConnection(conn))
		}
	}()
	works, err := preflightTables(ctx, conn, request, input, phase)
	if err != nil {
		return nil, err
	}
	var committed []TablePlan
	var failures []error
	for i, work := range works {
		migrationprogress.Update(ctx, "Applying CSV table "+work.meta.Name, i, len(works))
		rejected, fatal := applyTable(ctx, conn, work)
		if fatal != nil {
			return committed, errors.Join(errors.Join(failures...), rejected, fatal)
		}
		if rejected != nil {
			failures = append(failures, rejected)
			continue
		}
		committed = append(committed, work.plan)
	}
	migrationprogress.Update(ctx, "Finished CSV tables", len(works), len(works))
	return committed, errors.Join(failures...)
}

func discardCSVConnection(conn *sql.Conn) error {
	err := conn.Raw(func(any) error { return driver.ErrBadConn })
	if errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) {
		return nil
	}
	return err
}

func preflightTables(ctx context.Context, conn *sql.Conn, request ApplyOptions, input Bundle, phase string) (_ []tableWork, returnErr error) {
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, err
	}
	defer rollback(tx, &returnErr)
	works, err := inspectReviewedPhase(ctx, tx, request, input, phase)
	if err != nil {
		return nil, err
	}
	return tableApplyOrder(works)
}

func applyTable(ctx context.Context, conn *sql.Conn, expected tableWork) (rejected, fatal error) {
	ctx, finish := migrationprogress.Start(ctx, "Apply CSV table "+expected.meta.Name)
	defer func() { finish(errors.Join(rejected, fatal)) }()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, err
	}
	defer rollback(tx, &fatal)
	work, err := prepareTable(ctx, tx, expected.meta.Name, expected.files, expected.baseFiles)
	if err != nil {
		return nil, err
	}
	if err := work.stageForReview(ctx, tx); err != nil {
		return nil, err
	}
	if work.plan != expected.plan {
		return nil, fmt.Errorf("CSV schema or row state changed for %s; generate a fresh preview", work.meta.Name)
	}
	for _, deleting := range []bool{false, true} {
		if !work.hasChanges(deleting) {
			continue
		}
		if err := work.executeStaged(ctx, tx, deleting); err != nil {
			if ctx.Err() == nil && isTableRejection(err) {
				return err, nil
			}
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, "DROP TABLE "+staging); err != nil {
		return nil, err
	}
	migrationprogress.Update(ctx, "Committing CSV table "+work.meta.Name, 0, 0)
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("CSV commit for %s could not be confirmed: %w", work.meta.Name, err)
	}
	return nil, nil
}

func (w tableWork) hasChanges(deleting bool) bool {
	if deleting {
		return w.plan.ExplicitDeletes+w.plan.SnapshotDeletes > 0
	}
	return w.plan.Inserts+w.plan.Updates > 0
}

type tableWriteError struct {
	table, action string
	cause         error
}

func (e *tableWriteError) Error() string {
	return fmt.Sprintf("%s: CSV %s rejected by SQL Server: %s", e.table, e.action, databaseError(e.cause))
}

func isTableRejection(err error) bool {
	var write *tableWriteError
	var sqlErr mssql.Error
	var fatal mssql.ServerError
	return errors.As(err, &write) && !errors.As(write.cause, &fatal) &&
		errors.As(write.cause, &sqlErr) && sqlErr.Class < 20
}

func reportCSVFailure(results []TablePlan, err error) error {
	var tables []string
	for _, result := range results {
		if result.Inserts+result.Updates+result.ExplicitDeletes+result.SnapshotDeletes > 0 {
			tables = append(tables, result.Table)
		}
	}
	if len(tables) == 0 {
		return err
	}
	return fmt.Errorf("CSV changes committed to %s before apply failed: %w", strings.Join(tables, ", "), err)
}

func tableApplyOrder(works []tableWork) ([]tableWork, error) {
	tables := make(map[string]*tableWork, len(works))
	for i := range works {
		tables[works[i].meta.Name] = &works[i]
	}
	dependencies := map[string][]string{}
	for name, child := range tables {
		for _, relation := range child.meta.Relations {
			parent := tables[relation.Parent]
			if relation.Child != name || relation.Parent == name || parent == nil {
				continue
			}
			if child.hasChanges(false) && parent.hasChanges(false) {
				dependencies[name] = append(dependencies[name], relation.Parent)
			}
			if parent.hasChanges(true) && (child.hasChanges(true) || !parent.hasChanges(false) && child.hasChanges(false)) {
				dependencies[relation.Parent] = append(dependencies[relation.Parent], name)
			}
		}
	}
	order, err := orderByDependencies(tables, dependencies)
	if err != nil {
		return nil, fmt.Errorf("CSV table rollback cannot order whole tables; use rollbackOptions.scope: phase: %w", err)
	}
	return order, nil
}

func orderByDependencies(tables map[string]*tableWork, dependencies map[string][]string) ([]tableWork, error) {
	// A topological traversal visits the foreign key prerequisites before each table.
	for _, names := range dependencies {
		sort.Strings(names)
	}
	visiting, visited := map[string]bool{}, map[string]bool{}
	var order []tableWork
	var visit func(string) error
	visit = func(name string) error {
		if visited[name] {
			return nil
		}
		if visiting[name] {
			return fmt.Errorf("CSV foreign key cycle involving %s", name)
		}
		visiting[name] = true
		for _, dependency := range dependencies[name] {
			if err := visit(dependency); err != nil {
				return err
			}
		}
		visiting[name], visited[name] = false, true
		order = append(order, *tables[name])
		return nil
	}
	for _, name := range sortedKeys(tables) {
		if err := visit(name); err != nil {
			return nil, err
		}
	}
	return order, nil
}
