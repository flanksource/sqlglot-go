package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	embedded "github.com/fergusstrange/embedded-postgres"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

type shadowKey struct{}

// PostgreSQL majors print definitions differently, so the shadow always runs
// the target's own. Before 16, to_regprocedure fails on an unknown argument
// type instead of returning NULL, and discover relies on NULL.
var embeddedVersions = map[int]embedded.PostgresVersion{
	16: embedded.V16, 17: embedded.V17, 18: embedded.V18,
}

// ShadowSession shares the server, never schema state, between planning and
// pre/postcondition checks. A direct dialect call owns its own session. The
// server starts on first use, once the target's major version is known.
func ShadowSession(ctx context.Context, url string) (context.Context, func() error) {
	if ctx.Value(shadowKey{}) != nil && url == "" {
		return ctx, func() error { return nil }
	}
	if url == "" {
		url = os.Getenv("SQLGLOT_SHADOW_DATABASE_URL")
	}
	var server *shadowServer
	var once sync.Once
	var startErr error
	open := func(major int) (*shadowServer, error) {
		once.Do(func() { server, startErr = startShadow(url, major) })
		return server, startErr
	}
	return context.WithValue(ctx, shadowKey{}, open), func() error {
		if server == nil {
			return nil
		}
		return errors.Join(server.db.Close(), server.stop())
	}
}

type shadowServer struct {
	db   *sql.DB
	stop func() error
}

func startShadow(url string, major int) (*shadowServer, error) {
	stop := func() error { return nil }
	if url == "" {
		if os.Geteuid() == 0 {
			return nil, errors.New("embedded PostgreSQL cannot run as root; supply --shadow-database-url")
		}
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		port := listener.Addr().(*net.TCPAddr).AddrPort().Port()
		if err := listener.Close(); err != nil {
			return nil, err
		}
		dir, err := os.MkdirTemp("", "sqlglot-postgres-*")
		if err != nil {
			return nil, err
		}
		cfg := embedded.DefaultConfig().Version(embeddedVersions[major]).
			Port(uint32(port)).Password(rand.Text()).Database("shadow_" + rand.Text()).
			RuntimePath(filepath.Join(dir, "runtime")).Logger(io.Discard)
		pg := embedded.NewDatabase(cfg)
		if err := pg.Start(); err != nil {
			action := "start"
			// embedded-postgres reports every non-200 response, including
			// rate limits, as a missing version.
			for _, prefix := range []string{"no version found", "unable to connect to", "error fetching postgres", "download"} {
				if strings.HasPrefix(err.Error(), prefix) {
					action = "download"
					break
				}
			}
			return nil, errors.Join(fmt.Errorf("failed to %s embedded PostgreSQL %d; supply --shadow-database-url to use an existing database: %w", action, major, err), os.RemoveAll(dir))
		}
		stop = func() error { return errors.Join(pg.Stop(), os.RemoveAll(dir)) }
		url = cfg.GetConnectionURL() + "?sslmode=disable"
	}
	db, err := sql.Open("postgres", url)
	if err != nil {
		return nil, errors.Join(err, stop())
	}
	return &shadowServer{db, stop}, nil
}

func withShadow(ctx context.Context, target engine.Querier, run func(*sql.Tx) error) (err error) {
	ctx, closeSession := ShadowSession(ctx, "")
	defer func() { err = errors.Join(err, closeSession()) }()
	const identity = `SELECT pg_catalog.current_database(), pg_catalog.current_setting('server_version_num')::int / 10000`
	var live, shadow string
	var major, other int
	if err = target.QueryRowContext(ctx, identity).Scan(&live, &major); err != nil {
		return fmt.Errorf("identify target: %w", err)
	}
	if _, ok := embeddedVersions[major]; !ok {
		return fmt.Errorf("target is PostgreSQL %d; comparing functions, views and expressions requires PostgreSQL 16, 17 or 18", major)
	}
	open := ctx.Value(shadowKey{}).(func(int) (*shadowServer, error))
	server, err := open(major)
	if err != nil {
		return err
	}
	tx, err := server.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("connect to shadow database: %w", err)
	}
	defer func() { err = errors.Join(err, rollbackTx(tx)) }()
	// Check the very connection that will execute the DDL. DSNs can alias
	// one another through DNS, proxies, Unix sockets or different roles.
	if err = tx.QueryRowContext(ctx, identity).Scan(&shadow, &other); err != nil {
		return fmt.Errorf("identify shadow: %w", err)
	}
	if other != major {
		return fmt.Errorf("shadow database is PostgreSQL %d but the target is PostgreSQL %d; supply a shadow with the target's major version", other, major)
	}
	if live == shadow {
		const system = `SELECT system_identifier FROM pg_catalog.pg_control_system()`
		var a, b string
		if target.QueryRowContext(ctx, system).Scan(&a) != nil || tx.QueryRowContext(ctx, system).Scan(&b) != nil || a == b {
			return fmt.Errorf("shadow database must be distinct from target %q; use a different database name", live)
		}
	}
	var path string
	if err = target.QueryRowContext(ctx, `SELECT array_to_string(ARRAY(SELECT quote_ident(n) FROM unnest(current_schemas(false)) n), ',')`).Scan(&path); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='10s'; SET LOCAL check_function_bodies=off`); err != nil {
		return err
	}
	if err = setConfig(ctx, tx, "search_path", path, true); err != nil {
		return err
	}
	return run(tx)
}
