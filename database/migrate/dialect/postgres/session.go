package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/sqlglot-go/migrate/engine"
	"github.com/lib/pq"
)

const (
	// migrationLock is the advisory lock every migration unit holds, so two
	// units never plan or apply against the same schema at once.
	migrationLock = 7561364747649
	// defaultLockTimeout bounds lock waits when the caller sets none.
	defaultLockTimeout = 2 * time.Second
	cleanupTimeout     = 5 * time.Second
)

func lockTimeout(timeout time.Duration) string {
	if timeout == 0 {
		timeout = defaultLockTimeout
	}
	return fmt.Sprintf("%dms", max(1, timeout.Milliseconds()))
}

// unitSettings are the session settings a unit runs under. PostgreSQL would
// otherwise check a function body held as a string when a rebuild creates it: it
// may name objects through another search_path than the migration's, or read a
// view the unit has yet to re-create.
func unitSettings(timeout time.Duration) [][2]string {
	return [][2]string{
		{"lock_timeout", lockTimeout(timeout)},
		{"check_function_bodies", "off"},
	}
}

func setConfig(ctx context.Context, q engine.Querier, name, value string, local bool) error {
	if _, err := q.ExecContext(ctx, "SELECT set_config($1, $2, $3)", name, value, local); err != nil {
		return fmt.Errorf("set %s: %w", name, err)
	}
	return nil
}

// Open starts a unit. A transactional unit is one transaction whose settings
// and advisory lock end with it. A non-transactional unit has no such scope, so
// it takes a session-level advisory lock and changes the connection's settings,
// and Finish releases the lock and puts the settings back.
func (backend) Open(ctx context.Context, conn *sql.Conn, opts engine.SessionOptions) (engine.UnitSession, error) {
	if opts.Transactional {
		var replay bool
		session, err := engine.TxSession(ctx, conn, func(ctx context.Context, q engine.Querier) error {
			for _, s := range unitSettings(opts.LockTimeout) {
				if err := setConfig(ctx, q, s[0], s[1], true); err != nil {
					return err
				}
			}
			if _, err := q.ExecContext(ctx, fmt.Sprintf("SELECT pg_advisory_xact_lock(%d)", migrationLock)); err != nil {
				return fmt.Errorf("acquire migration lock: %w", err)
			}
			if opts.Ownership != nil {
				var err error
				replay, err = recordOwnership(ctx, q, opts.Ownership)
				return err
			}
			return nil
		})
		session.OwnershipApplied = replay
		return session, err
	}
	return openConnection(ctx, conn, opts)
}

func openConnection(ctx context.Context, conn *sql.Conn, opts engine.SessionOptions) (engine.UnitSession, error) {
	settings := unitSettings(opts.LockTimeout)
	previous := make([]string, len(settings))
	for i, s := range settings {
		if err := conn.QueryRowContext(ctx, "SELECT current_setting($1)", s[0]).Scan(&previous[i]); err != nil {
			return engine.UnitSession{}, fmt.Errorf("read %s: %w", s[0], err)
		}
	}
	restore := func(ctx context.Context) error {
		for i, s := range settings {
			if err := setConfig(ctx, conn, s[0], previous[i], false); err != nil {
				return err
			}
		}
		return nil
	}
	for _, s := range settings {
		if err := setConfig(ctx, conn, s[0], s[1], false); err != nil {
			return engine.UnitSession{}, errors.Join(err, discardOnFailure(ctx, conn, restore))
		}
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("SELECT pg_advisory_lock(%d)", migrationLock)); err != nil {
		return engine.UnitSession{}, errors.Join(fmt.Errorf("acquire migration lock: %w", err), discardOnFailure(ctx, conn, restore))
	}
	return engine.UnitSession{Q: conn, Finish: func(ctx context.Context, _ bool) error {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		return discardOnFailure(cleanup, conn, func(ctx context.Context) error {
			var released bool
			if err := conn.QueryRowContext(ctx, fmt.Sprintf("SELECT pg_advisory_unlock(%d)", migrationLock)).Scan(&released); err != nil {
				return fmt.Errorf("release migration lock: %w", err)
			}
			if !released {
				return errors.New("release migration lock: the session did not hold it")
			}
			return restore(ctx)
		})
	}}, nil
}

// withEmptySearchPath runs read with an empty search_path, as pg_dump does.
// PostgreSQL then prints every name in a definition with its schema, so what is
// recorded neither changes with the caller's search_path nor means something
// else when it is created under another one.
func withEmptySearchPath(ctx context.Context, q engine.Querier, read func(engine.Querier) error) error {
	return withCatalogRead(ctx, q, func(q engine.Querier) error {
		if err := setConfig(ctx, q, "search_path", "", true); err != nil {
			return err
		}
		return read(q)
	})
}

// discardOnFailure runs cleanup; when it fails the connection still carries a
// lock or a changed setting, so it is marked bad and the pool closes it
// instead of handing it to the next caller.
func discardOnFailure(ctx context.Context, conn *sql.Conn, cleanup func(context.Context) error) error {
	err := cleanup(ctx)
	if err == nil {
		return nil
	}
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	return err
}

// ErrDDLLockTimeout distinguishes a blocked statement from contention for
// the migration advisory lock. Retrying DDL queues new readers behind it.
var ErrDDLLockTimeout = errors.New("schema lock timeout; end the blocking transaction and retry")

func (backend) Exec(ctx context.Context, q engine.Querier, s engine.Statement) error {
	_, err := q.ExecContext(ctx, s.SQL)
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
		return fmt.Errorf("%w: %w", ErrDDLLockTimeout, err)
	}
	return err
}

type transactionStarter interface {
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}

// withCatalogRead runs fn where nothing it does is kept: in a transaction rolled
// back afterwards, or, when q already is one, in a savepoint rolled back to.
func withCatalogRead(ctx context.Context, q engine.Querier, fn func(engine.Querier) error) (returnErr error) {
	switch c := q.(type) {
	case transactionStarter:
		tx, err := c.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return fmt.Errorf("begin catalog transaction: %w", err)
		}
		defer func() { returnErr = errors.Join(returnErr, rollbackTx(tx)) }()
		q = tx
	case *sql.Tx:
		if _, err := c.ExecContext(ctx, "SAVEPOINT sqlglot_catalog"); err != nil {
			return fmt.Errorf("open catalog savepoint: %w", err)
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
			defer cancel()
			_, undo := c.ExecContext(cleanup, "ROLLBACK TO SAVEPOINT sqlglot_catalog")
			_, release := c.ExecContext(cleanup, "RELEASE SAVEPOINT sqlglot_catalog")
			returnErr = errors.Join(returnErr, undo, release)
		}()
	default:
		return fmt.Errorf("cannot read catalogs through a %T: it can neither begin a transaction nor is one", q)
	}
	if _, err := q.ExecContext(ctx, `SET LOCAL lock_timeout = '500ms'; SET LOCAL statement_timeout = '10s'`); err != nil {
		return fmt.Errorf("set catalog timeouts: %w", err)
	}
	return fn(q)
}

func rollbackTx(tx *sql.Tx) error {
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		return fmt.Errorf("roll back transaction: %w", err)
	}
	return nil
}
