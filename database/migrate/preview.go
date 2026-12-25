package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"slices"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/postgres"
	scriptserver "github.com/flanksource/sqlglot-go/database/migrate/scripts/sqlserver"
	"github.com/flanksource/sqlglot-go/database/migrate/security"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

// Preview is what PreviewBundle plans. For PostgreSQL and SQLite, Artifact is
// the engine's reviewed artifact: its changes (forced rebuilds carry their
// cause), preserved drops, refusals, warnings and units with their ordered
// statements and preconditions. Without WithReviewedPlan it is what an
// unreviewed Apply would run: the drops of undeclared columns are not in it
// (Warnings names each one), so it holds no change when nothing else is left to
// run. Security is the reviewed plan of the bundle's roles and permissions,
// applied after the schema artifact or script plan. A non-empty Advisory marks a
// bundle whose scripts the artifact does not carry, so it must not be applied
// as the whole migration.
type Preview struct {
	Artifact       *engine.Artifact       `json:"artifact,omitempty"`
	Advisory       []string               `json:"advisory,omitempty"`
	Scripts        []ScriptAnalysis       `json:"scripts,omitempty"`
	ScriptPlan     *scriptserver.PlanFile `json:"scriptPlan,omitempty"`
	Security       *security.Artifact     `json:"security,omitempty"`
	Warnings       []string               `json:"warnings,omitempty"`
	Error          string                 `json:"error,omitempty"`
	TableSelection bool                   `json:"-"`
}

// PreviewBundle inspects and plans without executing scripts or creating metadata.
// PostgreSQL and SQLite script bundles yield advisory schema plans until phased
// artifacts are supported.
func PreviewBundle(ctx context.Context, db *sql.DB, dialect string, files fs.FS, opts ...Option) (result Preview, returnErr error) {
	defer func() {
		if returnErr != nil {
			result.Error = returnErr.Error()
		}
	}()
	if files == nil {
		return result, fmt.Errorf("schema filesystem is nil")
	}
	cfg := resolveOptions(opts)
	if err := refuseDefinitions(cfg, dialect); err != nil {
		return result, err
	}
	ctx, closeShadow := postgres.ShadowSession(ctx, cfg.shadowDatabaseURL)
	defer func() { returnErr = errors.Join(returnErr, closeShadow()) }()
	if cfg.stage != nil && dialect != "sqlserver" {
		return result, fmt.Errorf("deployment stages require a SQL Server bundle")
	}
	if dialect != "sqlserver" {
		if err := refuseScriptPolicy(cfg, dialect); err != nil {
			return result, err
		}
	}
	selectedTables, err := previewSelectedTables(ctx, db, dialect, files, cfg)
	if err != nil {
		return result, err
	}
	if selectedTables != nil {
		result.Artifact, result.TableSelection = selectedTables, true
		return result, nil
	}
	scripts, err := loadScripts(files, cfg)
	if err != nil {
		return result, err
	}
	for _, name := range scriptPaths(scripts) {
		s := scripts[name]
		a := AnalyzeScript(s.content, dialect)
		a.Path, a.Phase = s.path, string(s.phase)
		result.Scripts = append(result.Scripts, a)
		if s.phase == phasePre && (a.Kind == "ddl" || a.Kind == "mixed" || a.Kind == "unknown") {
			result.Warnings = append(result.Warnings, fmt.Sprintf("pre-script %s is %s; preview uses the current database without executing it", s.path, a.Kind))
		}
	}
	if dialect == "sqlserver" && (len(scripts) > 0 || cfg.scriptPolicy != nil || cfg.stage != nil) {
		plan, err := planSQLServer(ctx, db, files, cfg)
		if err != nil {
			return result, err
		}
		result.ScriptPlan = &plan.File
		result.Warnings = append(result.Warnings, plan.Warnings...)
		return result, result.addSecurity(ctx, db, plan.Security)
	}
	loaded, err := loadHCL(hclSource{FS: files, Dir: cfg.dir, Input: cfg.input, Dialect: dialect, AllowEmpty: dialect == "postgres" && (cfg.definitions != "" || cfg.allowEmptyDefinitions)})
	if err != nil {
		return result, err
	}
	if dialect == "sqlite" && !loaded.Security.Empty() {
		return result, fmt.Errorf("SQLite migrations do not support roles or permissions")
	}
	var advisory []string
	if len(scripts) > 0 {
		advisory = append(advisory, "SQL scripts require phased reviewed artifacts")
	}
	selected, err := previewSchema(ctx, db, dialect, previewInput{files: files, hcl: loaded, cfg: cfg})
	if err != nil {
		return result, err
	}
	result.Artifact = selected.Artifact
	result.Advisory = slices.Clone(advisory)
	result.Warnings = append(result.Warnings, advisory...)
	result.Warnings = append(result.Warnings, selected.Warnings...)
	if result.Artifact != nil && dialect == "postgres" {
		result.Warnings = append(result.Warnings, result.Artifact.Warnings...)
	}
	schema := cfg.schema
	if dialect == "sqlserver" {
		schema = sqlServerSchema
	}
	return result, result.addSecurity(ctx, db, loaded.securityRequest(dialect, schema))
}

// addSecurity plans the declared roles and permissions against the live
// database, before the schema step runs: a star target covers the tables the
// bundle declares as well as the live ones.
func (p *Preview) addSecurity(ctx context.Context, db *sql.DB, req security.PlanRequest) error {
	if req.Spec.Empty() {
		return nil
	}
	artifact, err := security.PlanLive(ctx, db, req)
	if err != nil {
		return err
	}
	p.Security = &artifact
	p.Warnings = append(p.Warnings, artifact.Warnings...)
	return nil
}

// previewInput is the bundle a schema preview plans toward.
type previewInput struct {
	files fs.FS
	hcl   loadedHCL
	cfg   options
}

// previewSchema plans the bundle's schema against the live database: every
// change the scope allows under WithReviewedPlan, otherwise what an unreviewed
// apply would run.
func previewSchema(ctx context.Context, db *sql.DB, dialect string, in previewInput) (unreviewedSelection, error) {
	if dialect == "sqlserver" {
		return previewSQLServer(ctx, db, in.files, in.cfg)
	}
	if in.cfg.routines != "" {
		return unreviewedSelection{}, fmt.Errorf("bundle previews do not support routines")
	}
	step, err := previewSchemaStep(dialect, in.hcl, in.cfg)
	if err != nil {
		return unreviewedSelection{}, err
	}
	if in.cfg.reviewedPlan {
		full, err := step.plan(ctx, db, changeSelection{})
		return unreviewedSelection{Artifact: &full}, err
	}
	return step.planUnreviewed(ctx, db)
}

func previewSchemaStep(dialect string, hcl loadedHCL, cfg options) (schemaStep, error) {
	switch dialect {
	case "sqlite":
		if cfg.schema != defaultSchema {
			return schemaStep{}, fmt.Errorf("SQLite bundle schema must be public")
		}
		return sqliteStep(hcl, cfg)
	case "postgres":
		return postgresStep(hcl, cfg)
	default:
		return schemaStep{}, fmt.Errorf("unsupported bundle preview dialect %q", dialect)
	}
}
