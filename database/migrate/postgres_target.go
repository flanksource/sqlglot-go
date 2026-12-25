package migrate

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	pgdialect "github.com/flanksource/sqlglot-go/database/migrate/dialect/postgres"
	"github.com/flanksource/sqlglot-go/database/migrate/security"
	native "github.com/flanksource/sqlglot-go/migrate"
	"github.com/lib/pq"
)

// metadataTables are the tables the bundle itself keeps in the migration
// schema. They are never declared, so under WithDrops they would otherwise be
// planned for removal. schema_migration_security is the security state older
// versions kept; security is now planned from the live catalog alone.
var metadataTables = []string{"schema_migration_scripts", "schema_migration_security", schemaLedgerTable}

func validatePostgresApply(connection string, schemaFS fs.FS, cfg options) error {
	if err := refuseScriptPolicy(cfg, "PostgreSQL"); err != nil {
		return err
	}
	if strings.TrimSpace(connection) == "" {
		return errors.New("connection string is empty")
	}
	return validatePostgresBundle(schemaFS, cfg)
}

func validatePostgresBundle(schemaFS fs.FS, cfg options) error {
	if schemaFS == nil {
		return errors.New("schema filesystem is nil")
	}
	if err := ValidateSchemaName(cfg.schema); err != nil {
		return fmt.Errorf("migration schema: %w", err)
	}
	return refuseRoutines(cfg, "PostgreSQL")
}

// postgresBundle is everything a PostgreSQL bundle declares, read and checked
// before the database is touched.
type postgresBundle struct {
	scripts  map[string]*script
	security security.PlanRequest
	step     schemaStep
}

func loadPostgresBundle(schemaFS fs.FS, cfg options) (postgresBundle, error) {
	scripts, err := loadScripts(schemaFS, cfg)
	if err != nil {
		return postgresBundle{}, err
	}
	loaded, err := loadHCL(hclSource{Dialect: pgdialect.Name, FS: schemaFS, Dir: cfg.dir, Input: cfg.input, AllowEmpty: cfg.definitions != "" || cfg.allowDrops})
	if err != nil {
		return postgresBundle{}, err
	}
	step, err := postgresStep(loaded, cfg)
	if err != nil {
		return postgresBundle{}, err
	}
	return postgresBundle{scripts: scripts, security: loaded.securityRequest(pgdialect.Name, cfg.schema), step: step}, nil
}

// postgresStep evaluates the HCL (variables included), moves its public schema
// to the target one and plans toward the result.
func postgresStep(loaded loadedHCL, cfg options) (schemaStep, error) {
	missingHCL := len(loaded.Parser.Files()) == 0
	if missingHCL {
		if _, diagnostics := loaded.Parser.ParseHCL([]byte(`schema "public" {}`), "schema.hcl"); diagnostics.HasErrors() {
			return schemaStep{}, diagnostics
		}
	}
	realm, declarations, err := pgdialect.EvalHCL(loaded.Parser, cfg.input)
	if err != nil {
		return schemaStep{}, err
	}
	if err := remapDesiredSchema(realm, cfg.schema); err != nil {
		return schemaStep{}, fmt.Errorf("scope desired schema: %w", err)
	}
	if len(realm.Schemas) != 1 {
		return schemaStep{}, fmt.Errorf("expected one schema, got %d", len(realm.Schemas))
	}
	exclude := append(slices.Clone(cfg.exclude), "schema_migration_*")
	if err := atlasdriver.Exclude(realm.Schemas[0], exclude); err != nil {
		return schemaStep{}, err
	}
	desired, err := pgdialect.SchemaFromAtlas(realm.Schemas[0])
	if err != nil {
		return schemaStep{}, err
	}
	loaded.Properties.Attach(&desired)
	for _, d := range declarations.Definitions {
		if d.Name.Schema != cfg.schema {
			return schemaStep{}, fmt.Errorf("%s %s: schema-scoped bundles cannot remap %s SQL from %s to %s; declare schema %q in the HCL and qualify the SQL with it", d.Kind, d.Name.Name, d.Kind, d.Name.Schema, cfg.schema, cfg.schema)
		}
		desired.Definitions = append(desired.Definitions, d)
	}
	var definitionHash string
	if cfg.definitions != "" {
		var files map[string]string
		files, definitionHash, err = readDefinitions(loaded.FS, cfg.definitions)
		if err != nil {
			return schemaStep{}, err
		}
		if err := pgdialect.AddDefinitions(files, cfg.schema, &desired); err != nil {
			return schemaStep{}, err
		}
	}
	return schemaStep{
		DefinitionHash: definitionHash,
		Removals: pgdialect.RemovalScope{
			Definitions: cfg.definitions != "" || len(declarations.Definitions) != 0,
			GuardHCL:    cfg.allowDrops && missingHCL,
			GuardSQL:    cfg.definitions != "" && !cfg.allowEmptyDefinitions && !slices.ContainsFunc(desired.Definitions, func(d native.Definition) bool { return d.CreateSQL != "" }),
		},
		Dialect: pgdialect.Name, Schema: cfg.schema, Desired: atlasdriver.WithPartial(desired, loaded.Partial),
		AllowDrops: cfg.allowDrops, Exclude: exclude,
	}, nil
}

func applyPostgres(ctx context.Context, connection string, schemaFS fs.FS, cfg options) (returnErr error) {
	if err := validatePostgresApply(connection, schemaFS, cfg); err != nil {
		return err
	}
	bundle, err := loadPostgresBundle(schemaFS, cfg)
	if err != nil {
		return err
	}
	scopedConnection := connection
	if cfg.schema != defaultSchema {
		scopedConnection, err = ConnectionForSchema(connection, cfg.schema)
		if err != nil {
			return err
		}
	}
	db, err := sql.Open("postgres", scopedConnection)
	if err != nil {
		return fmt.Errorf("open SQL migration database: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, db.Close()) }()
	return bundle.apply(ctx, db, cfg)
}

// applyPostgresDB runs the bundle on the caller's handle. The handle cannot be
// scoped to another schema, and the script phases and metadata tables resolve
// unqualified names through its search_path, so only the default schema is
// accepted, and only when the handle's search_path resolves to it.
func applyPostgresDB(ctx context.Context, db *sql.DB, schemaFS fs.FS, cfg options) error {
	if err := refuseScriptPolicy(cfg, "PostgreSQL"); err != nil {
		return err
	}
	if err := validatePostgresBundle(schemaFS, cfg); err != nil {
		return err
	}
	if cfg.schema != defaultSchema {
		return fmt.Errorf("WithDB cannot scope search_path to schema %q on a handle it does not own: pass a connection string", cfg.schema)
	}
	bundle, err := loadPostgresBundle(schemaFS, cfg)
	if err != nil {
		return err
	}
	if err := requireCurrentSchema(ctx, db, cfg.schema); err != nil {
		return err
	}
	return bundle.apply(ctx, db, cfg)
}

// requireCurrentSchema refuses a handle whose search_path resolves unqualified
// names to another schema: the scripts and metadata tables would land there,
// while the schema units write the migrated schema.
func requireCurrentSchema(ctx context.Context, db *sql.DB, schemaName string) error {
	var current sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&current); err != nil {
		return fmt.Errorf("read the WithDB handle's current schema: %w", err)
	}
	if !current.Valid {
		return fmt.Errorf("WithDB handle's search_path names no existing schema, but the migration manages schema %q: scope the handle's search_path to %q or pass a connection string", schemaName, schemaName)
	}
	if current.String != schemaName {
		return fmt.Errorf("WithDB handle resolves unqualified names to schema %q (its search_path), but the migration manages schema %q: scope the handle's search_path to %q or pass a connection string", current.String, schemaName, schemaName)
	}
	return nil
}

// apply runs the pre scripts, the schema step, the post scripts and the
// security reconciliation, in that order.
func (b postgresBundle) apply(ctx context.Context, db *sql.DB, cfg options) (returnErr error) {
	ctx, closeShadow := pgdialect.ShadowSession(ctx, cfg.shadowDatabaseURL)
	defer func() { returnErr = errors.Join(returnErr, closeShadow()) }()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("connect SQL migration database: %w", err)
	}
	if err := pgdialect.CheckStorageVersion(ctx, db, b.step.Desired); err != nil {
		return err
	}
	if b.step.Removals.GuardHCL || b.step.Removals.GuardSQL {
		desired := b.step.Desired
		if err := b.step.Removals.AddRemovals(ctx, db, cfg.schema, &desired, b.step.Exclude); err != nil {
			return err
		}
	}
	// With definitions, defer schema creation until we know which scripts run.
	if cfg.schema != defaultSchema && cfg.definitions == "" {
		if _, err := db.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS "+pq.QuoteIdentifier(cfg.schema)); err != nil {
			return fmt.Errorf("create schema %q: %w", cfg.schema, err)
		}
	}
	scope := migrationScope(cfg.schema, cfg.name)
	selected, err := selectScripts(ctx, db, scope, b.scripts)
	if err != nil {
		return err
	}
	ordered, err := topologicalScripts(b.scripts, selected)
	if err != nil {
		return err
	}
	ledger := b.ledger(scope, ordered)
	ledger.Replan = ledger.Replan || cfg.detectDrift
	if cfg.definitions != "" {
		// Pre-scripts can supply objects the definitions need, even on runs: always.
		hasPre := slices.ContainsFunc(ordered, func(s *script) bool { return s.phase == phasePre })
		ledger.Replan = ledger.Replan || hasPre
		ledger.Planned, err = b.preflight(ctx, db, ledger, hasPre)
		if err != nil {
			return err
		}
	}
	if err := ensureMetadataTables(ctx, db); err != nil {
		return err
	}
	if err := runScriptPhase(ctx, db, scriptPhaseOptions{Scope: scope, Ordered: ordered, Phase: phasePre}); err != nil {
		return err
	}
	if err := b.step.runRecorded(ctx, db, ledger); err != nil {
		return err
	}
	if err := runScriptPhase(ctx, db, scriptPhaseOptions{Scope: scope, Ordered: ordered, Phase: phasePost}); err != nil {
		return err
	}
	return applySecurity(ctx, db, b.security)
}

// Prepare the schema for scripts, but only bind before writes if no pre-script runs.
func (b postgresBundle) preflight(ctx context.Context, db *sql.DB, ledger schemaLedger, hasPre bool) (*unreviewedSelection, error) {
	if !ledger.Replan {
		hash, err := b.step.desiredHash(ledger.Scripts)
		if err != nil {
			return nil, err
		}
		recorded, err := recordedSchemaHash(ctx, db, ledger.Scope)
		var pgErr *pq.Error
		if err != nil && (!errors.As(err, &pgErr) || pgErr.Code != "42P01") {
			return nil, err
		}
		if recorded == hash {
			return nil, nil
		}
	}
	if b.step.Schema == defaultSchema {
		if hasPre {
			return nil, nil
		}
		planned, err := b.step.planUnreviewed(ctx, db)
		return &planned, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS "+pq.QuoteIdentifier(b.step.Schema)); err != nil {
		return nil, fmt.Errorf("create schema %q: %w", b.step.Schema, err)
	}
	if hasPre {
		return nil, tx.Commit()
	}
	planned, err := b.step.planUnreviewed(ctx, tx)
	if err != nil {
		return nil, err
	}
	return &planned, tx.Commit()
}

// ledger identifies the bundle's scripts by path and content, and replans when
// a pre script that is not `runs: always` runs before the schema step.
func (b postgresBundle) ledger(scope string, ordered []*script) schemaLedger {
	ledger := schemaLedger{Scope: scope}
	if b.step.DefinitionHash != "" {
		ledger.Scripts = append(ledger.Scripts, "definitions:"+b.step.DefinitionHash)
	}
	for _, s := range b.scripts {
		ledger.Scripts = append(ledger.Scripts, s.id+":"+hex.EncodeToString(s.hash))
	}
	slices.Sort(ledger.Scripts)
	ledger.Replan = slices.ContainsFunc(ordered, func(s *script) bool { return s.phase == phasePre && !s.always })
	return ledger
}
