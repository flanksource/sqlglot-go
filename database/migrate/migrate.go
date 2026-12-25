// Package migrate applies declarative Atlas HCL schemas to PostgreSQL, SQLite
// and SQL Server databases, and on SQL Server also the stored procedures and
// functions declared as .sql files (WithRoutines).
package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
	"github.com/flanksource/sqlglot-go/database/target"
	"github.com/lib/pq"
	mssql "github.com/microsoft/go-mssqldb"
	"github.com/zclconf/go-cty/cty"
	"modernc.org/sqlite"
)

type options struct {
	shadowDatabaseURL string

	dir                   string
	name                  string
	schema                string
	schemaSet             bool
	routines              string
	definitions           string
	allowEmptyDefinitions bool
	exclude               []string
	allowDrops            bool
	input                 map[string]cty.Value
	db                    *sql.DB
	scriptPolicy          *ScriptPolicy
	scriptSources         map[string]scripts.Source
	stage                 *DeploymentStage
	reviewedPlan          bool
	detectDrift           bool
}

// Option configures an HCL migration.
type Option func(*options)

// WithShadowDatabaseURL uses a dedicated PostgreSQL database instead of starting an embedded server.
func WithShadowDatabaseURL(url string) Option { return func(o *options) { o.shadowDatabaseURL = url } }

// WithDir selects the root containing colocated HCL and SQL migrations.
func WithDir(dir string) Option {
	return func(o *options) { o.dir = strings.Trim(path.Clean(dir), "/") }
}

// WithDefinitions declares PostgreSQL functions, views, triggers and function
// permissions from .sql files under dir, relative to the filesystem root.
// Removing a declaration drops the object when this is its last owning bundle.
func WithDefinitions(dir string) Option {
	return func(o *options) { o.definitions = path.Clean(strings.Trim(dir, "/")) }
}

// WithAllowEmptyDefinitions permits a missing or empty PostgreSQL definitions
// directory to remove objects previously recorded by this bundle.
func WithAllowEmptyDefinitions() Option {
	return func(o *options) { o.allowEmptyDefinitions = true }
}

func refuseDefinitions(cfg options, dialect string) error {
	if cfg.definitions != "" && dialect != "postgres" {
		return fmt.Errorf("%s migrations do not support WithDefinitions; only PostgreSQL does", dialect)
	}
	return nil
}

// WithName sets the metadata scope used for SQL hashes and definition ownership.
// It should be stable and unique for each migration bundle sharing a database.
func WithName(name string) Option {
	return func(o *options) { o.name = strings.TrimSpace(name) }
}

// WithSchema selects the PostgreSQL schema used for the complete migration lifecycle.
// SQLite accepts only the default public schema declared by portable HCL bundles,
// and SQL Server only dbo.
func WithSchema(name string) Option {
	return func(o *options) { o.schema, o.schemaSet = name, true }
}

// WithVariables supplies values for HCL variable blocks and security expressions.
func WithVariables(input map[string]cty.Value) Option {
	return func(o *options) { o.input = input }
}

// WithExclude hides database objects from the plan: they are removed from the
// live schema and from the declared one before they are compared, so they are
// neither created, altered nor dropped. Values use Atlas's schema inspection
// patterns (for example "table" or "table.column"); SQLite accepts whole
// tables only, because it rebuilds a table from what the plan can see.
func WithExclude(patterns ...string) Option {
	return func(o *options) { o.exclude = append(o.exclude, patterns...) }
}

// WithDrops makes the bundle the complete description of its schema: the plan
// is planned in the engine's complete scope, so anything the HCL does not
// declare (tables, types, columns, indexes, keys, checks) is dropped, and every
// drop it plans runs. Without it the scope is declared: only what the HCL names
// is managed, so an undeclared table or type is never dropped, and the columns
// a declared table lacks stay (they are reported, each time, as a warning). A
// table declared `partial = true` keeps every member it does not name, with or
// without WithDrops. The bundle's own metadata tables are never dropped.
func WithDrops() Option {
	return func(o *options) { o.allowDrops = true }
}

// WithReviewedPlan plans every change the scope allows, column drops included,
// for a reviewer to select and acknowledge. Without it a plan is what an
// unreviewed Apply runs, which leaves out the drop of a column of a declared
// table (unless WithDrops).
func WithReviewedPlan() Option {
	return func(o *options) { o.reviewedPlan = true }
}

// WithDetectDrift decides whether Apply inspects and plans a PostgreSQL or
// SQLite schema whose bundle is unchanged since its last apply. It is on by
// default, so every Apply compares the live database with the bundle and
// repairs a change made to it outside the bundle. WithDetectDrift(false) trusts
// the schema ledger instead: an unchanged bundle skips inspection and planning,
// which is faster, and a change made by hand stays until the bundle changes.
func WithDetectDrift(enabled bool) Option {
	return func(o *options) { o.detectDrift = enabled }
}

// WithDB runs the migration on an already open SQL Server, SQLite or
// PostgreSQL handle, with Apply's connection string left empty; the dialect
// comes from the handle's driver. Apply never closes db and never changes its
// pool settings. Every schema unit runs on a dedicated connection that sets and
// restores its own lock timeout, so a PostgreSQL handle needs no scoping; what
// it cannot do is move the script phases and metadata tables to another schema,
// so a PostgreSQL handle is accepted for the default schema only, and only
// when its current_schema() is that schema (WithSchema needs a connection
// string, which scopes search_path).
func WithDB(db *sql.DB) Option {
	return func(o *options) { o.db = db }
}

// Apply resolves the database target from connection, or from the WithDB
// handle, and reconciles HCL schemas.
//
// Apply is the unreviewed path: it plans the schema against the live database
// with the shared planner (engine.PlanLive) and applies the plan in the same
// call, acknowledging every destructive change of its own plan
// (engine.Acknowledgements). A table declaration is complete unless it says
// `partial = true`, so the members it omits are dropped: its indexes, keys and
// checks run, but the drop of a column does not, unless WithDrops. Each such
// column is reported as a warning every time, naming the three ways to settle
// it (declare it, mark the table partial, or WithDrops). The scope bounds the
// rest: declared by default, where an undeclared table or type is never
// dropped, and complete with WithDrops. Use the reviewed workflow when a person
// must approve the changes first.
//
// On PostgreSQL and SQLite, Apply records the hash of the desired schema it
// brought the database to in schema_migration_schema, per bundle scope; the
// hash covers the evaluated HCL, dialect, schema, drop scope, exclusions and
// the bundle's script contents. By default (WithDetectDrift) every Apply still
// inspects and plans the schema, so a change made to the database by hand
// outside the bundle is repaired. With WithDetectDrift(false) the next Apply of
// an unchanged bundle skips inspecting and planning the schema (scripts still
// follow their own hashes, and a pre script that runs makes it plan), so such
// a change is not repaired, and an undeclared column is not reported again,
// until the bundle changes. The reviewed workflow forgets the ledger of the
// schemas it applies to (ForgetRecordedSchemas), so the next Apply after a
// reviewed deploy plans again.
//
// PostgreSQL supports the complete HCL, SQL, security, and destructive-change
// lifecycle; the views that depend on a retyped column are dropped and
// re-created around the change from their live definitions. SQLite projects
// portable PostgreSQL-shaped HCL to tables, columns, and indexes, rebuilding
// tables when needed; undeclared tables are kept and undeclared columns are
// reported, not dropped, unless WithDrops is enabled.
// SQL Server (sqlserver:// URLs, ADO and odbc: strings) reconciles SQL Server HCL tables and the
// stored procedures and functions declared with WithRoutines, inspecting only
// the objects the bundle names; it refuses SQL scripts, security blocks,
// drops, rebuilds and schemas other than dbo.
func Apply(ctx context.Context, connection string, schemaFS fs.FS, opts ...Option) (returnErr error) {
	config := resolveOptions(opts)
	if config.db != nil {
		if strings.TrimSpace(connection) != "" {
			return errors.New("pass a connection string or WithDB, not both")
		}
		return applyDB(ctx, config.db, schemaFS, config)
	}
	if strings.TrimSpace(connection) == "" {
		return errors.New("connection string is empty")
	}
	target, err := dbtarget.Parse(connection)
	if err != nil {
		return err
	}
	switch target.Dialect {
	case dbtarget.SQLite:
		db, err := openSQLite(target.DSN)
		if err != nil {
			return err
		}
		defer func() { returnErr = errors.Join(returnErr, db.Close()) }()
		return applySQLite(ctx, db, schemaFS, config)
	case dbtarget.SQLServer:
		db, err := sql.Open("sqlserver", target.DSN)
		if err != nil {
			return fmt.Errorf("open SQL Server migration database: %w", err)
		}
		defer func() { returnErr = errors.Join(returnErr, db.Close()) }()
		return applySQLServer(ctx, db, schemaFS, config)
	case dbtarget.Postgres:
		return applyPostgres(ctx, target.DSN, schemaFS, config)
	default:
		return fmt.Errorf("unsupported migration dialect %q", target.Dialect)
	}
}

// applyDB dispatches a WithDB handle on its driver.
func applyDB(ctx context.Context, db *sql.DB, schemaFS fs.FS, config options) error {
	switch driver := db.Driver().(type) {
	case *mssql.Driver:
		return applySQLServer(ctx, db, schemaFS, config)
	case *sqlite.Driver:
		return applySQLite(ctx, db, schemaFS, config)
	case *pq.Driver:
		return applyPostgresDB(ctx, db, schemaFS, config)
	default:
		return fmt.Errorf("WithDB does not support database driver %T; use a SQL Server, SQLite or PostgreSQL (lib/pq) handle", driver)
	}
}

func resolveOptions(opts []Option) options {
	cfg := options{dir: ".", schema: defaultSchema, detectDrift: true}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.dir == "" {
		cfg.dir = "."
	}
	if cfg.name == "" {
		cfg.name = cfg.dir
		if cfg.name == "." {
			cfg.name = "default"
		}
	}
	cfg.exclude = append([]string(nil), cfg.exclude...)
	cfg.input = cloneVariables(cfg.input)
	return cfg
}

func cloneVariables(input map[string]cty.Value) map[string]cty.Value {
	if input == nil {
		return nil
	}
	cloned := make(map[string]cty.Value, len(input))
	for name, value := range input {
		cloned[name] = value
	}
	return cloned
}
