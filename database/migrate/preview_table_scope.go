package migrate

import (
	"context"
	"database/sql"
	"io/fs"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/internal/tablescope"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	planner "github.com/flanksource/sqlglot-go/migrate/sqlserver"
)

func previewSelectedTables(ctx context.Context, db *sql.DB, dialect string, files fs.FS, cfg options) (*engine.Artifact, error) {
	if !tablescope.Enabled(ctx) || cfg.stage != nil && (!cfg.stage.Schema || len(cfg.stage.Scripts) > 0) {
		return nil, nil
	}
	present, err := hasHCL(files, cfg.dir)
	if err != nil || !present {
		return nil, err
	}
	loaded, err := loadHCL(hclSource{FS: files, Dir: cfg.dir, Input: cfg.input, PartialInSource: dialect == "sqlserver"})
	if err != nil {
		return nil, err
	}
	step, err := selectedSchemaStep(dialect, loaded, cfg)
	if err != nil {
		return nil, err
	}
	bookkeeping, err := BookkeepingTables(dialect, step.Schema)
	if err != nil {
		return nil, err
	}
	return tablescope.PlanSchema(atlasdriver.WithExclude(ctx, step.Exclude), db, engine.PlanLiveRequest{
		Dialect: dialect, Scope: step.scope(), Desired: step.Desired,
	}, bookkeeping)
}

func selectedSchemaStep(dialect string, loaded loadedHCL, cfg options) (schemaStep, error) {
	if dialect != "sqlserver" {
		return previewSchemaStep(dialect, loaded, cfg)
	}
	if err := refuseSQLServerOptions(cfg); err != nil {
		return schemaStep{}, err
	}
	realm, err := evaluateSQLServerTables(loaded, cfg)
	if err != nil {
		return schemaStep{}, err
	}
	desired, err := planner.FromAtlas(realm)
	return schemaStep{Dialect: dialect, Schema: sqlServerSchema, Desired: desired}, err
}
