package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"ariga.io/atlas/sql/schema"
	"github.com/flanksource/commons/logger"
	"github.com/flanksource/sqlglot-go/database/atlas/sqlserver"
	backend "github.com/flanksource/sqlglot-go/database/migrate/scripts/sqlserver"
	"github.com/flanksource/sqlglot-go/database/migrate/security"
)

const (
	// sqlServerSchema is the only schema SQL Server migrations manage.
	sqlServerSchema = "dbo"
)

// applySQLServer plans the bundle and applies that plan: its pre scripts, the
// reconciliation of its HCL tables and WithRoutines routines against the dbo
// schema, then its post scripts. It inspects only the objects the bundle
// names, never drops an object the bundle does not declare, never drops a
// column (each column a declared table lacks is a logged warning), and runs no
// DDL when the database already matches. Scripts are recorded in
// dbo.sqlglot_migrations. The roles and permissions the HCL declares are
// reconciled last. The caller owns db.
func applySQLServer(ctx context.Context, db *sql.DB, schemaFS fs.FS, cfg options) error {
	plan, err := planSQLServer(ctx, db, schemaFS, cfg)
	if err != nil {
		return err
	}
	log := logger.GetLogger("migrate")
	for _, warning := range plan.Warnings {
		log.Warnf("%s", warning)
	}
	result, err := backend.Apply(ctx, db, plan.File, backend.WithSQLFiles(schemaFS))
	if err != nil {
		return err
	}
	log.V(1).Infof("SQL Server migration %s: %d scripts applied", result.Outcome, len(result.Applied))
	return applySecurity(ctx, db, plan.Security)
}

// sqlServerPlan is the read-only plan file of a bundle, the warnings for the
// undeclared columns its schema step leaves in place, and the security it declares.
type sqlServerPlan struct {
	File     backend.PlanFile
	Warnings []string
	Security security.PlanRequest
}

func planSQLServer(ctx context.Context, db *sql.DB, schemaFS fs.FS, cfg options) (sqlServerPlan, error) {
	bundle, err := loadSQLServerBundle(schemaFS, cfg)
	if err != nil {
		return sqlServerPlan{}, err
	}
	options, err := scriptOptions(db, bundle, cfg)
	if err != nil {
		return sqlServerPlan{}, err
	}
	plan := sqlServerPlan{Security: bundle.security}
	if bundle.declaresObjects() {
		selected, err := planSchemaStep(ctx, db, bundle, cfg)
		if err != nil {
			return sqlServerPlan{}, err
		}
		options.Schema, plan.Warnings = selected.Artifact, selected.Warnings
	}
	plan.File, err = backend.Plan(ctx, options)
	return plan, err
}

// sqlServerDesired builds the desired dbo schema from the HCL tables and the
// routine files, refusing what SQL Server migrations do not support, and the
// roles and permissions the HCL declares. The bundle's scripts are loaded by
// loadSQLServerBundle.
func sqlServerDesired(schemaFS fs.FS, cfg options) (*schema.Realm, security.PlanRequest, error) {
	if schemaFS == nil {
		return nil, security.PlanRequest{}, errors.New("schema filesystem is nil")
	}
	if err := refuseSQLServerOptions(cfg); err != nil {
		return nil, security.PlanRequest{}, err
	}
	realm, request, err := sqlServerTables(schemaFS, cfg)
	if err != nil {
		return nil, request, err
	}
	if cfg.routines != "" {
		if err := addRoutines(schemaFS, cfg.routines, realm.Schemas[0]); err != nil {
			return nil, request, err
		}
	}
	return realm, request, nil
}

func refuseSQLServerOptions(cfg options) error {
	switch {
	case cfg.schemaSet && cfg.schema != sqlServerSchema:
		return fmt.Errorf("SQL Server migrations support only schema %q, got %q", sqlServerSchema, cfg.schema)
	case cfg.allowDrops:
		return errors.New("SQL Server migrations do not support destructive changes (WithDrops)")
	case len(cfg.exclude) > 0:
		return errors.New("SQL Server migrations do not support WithExclude: only the declared objects are inspected")
	}
	return refuseDefinitions(cfg, "SQL Server")
}

func addRoutines(schemaFS fs.FS, dir string, target *schema.Schema) error {
	routines, err := loadRoutines(schemaFS, dir)
	if err != nil {
		return err
	}
	for _, routine := range routines {
		if _, exists := target.Table(routine.Name); exists {
			return fmt.Errorf("routine %s has the name of a declared table", routine.Name)
		}
		if err := routine.AddTo(target); err != nil {
			return err
		}
	}
	return nil
}

// sqlServerTables evaluates the bundle's HCL, if it has any, into a realm
// holding exactly the dbo schema, and reads its roles and permissions.
func sqlServerTables(schemaFS fs.FS, cfg options) (*schema.Realm, security.PlanRequest, error) {
	none := security.PlanRequest{Dialect: "sqlserver", Schema: sqlServerSchema}
	found, err := hasHCL(schemaFS, cfg.dir)
	if err != nil {
		return nil, none, err
	}
	if !found {
		return schema.NewRealm(schema.New(sqlServerSchema)), none, nil
	}
	loaded, err := loadHCL(hclSource{FS: schemaFS, Dir: cfg.dir, Input: cfg.input, PartialInSource: true})
	if err != nil {
		return nil, none, err
	}
	realm, err := evaluateSQLServerTables(loaded, cfg)
	return realm, loaded.securityRequest("sqlserver", sqlServerSchema), err
}

func evaluateSQLServerTables(loaded loadedHCL, cfg options) (*schema.Realm, error) {
	realm := &schema.Realm{}
	if err := sqlserver.EvalHCL.Eval(loaded.Parser, realm, cfg.input); err != nil {
		return nil, fmt.Errorf("evaluate HCL schemas for SQL Server: %w", err)
	}
	if len(realm.Schemas) == 0 && !loaded.Security.Empty() {
		return schema.NewRealm(schema.New(sqlServerSchema)), nil
	}
	if len(realm.Schemas) != 1 || realm.Schemas[0].Name != sqlServerSchema {
		return nil, fmt.Errorf("SQL Server HCL must declare exactly schema %q, got %s", sqlServerSchema, schemaNames(realm))
	}
	return realm, nil
}

func hasHCL(schemaFS fs.FS, dir string) (bool, error) {
	found := false
	err := fs.WalkDir(schemaFS, dir, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() && strings.EqualFold(path.Ext(name), ".hcl") {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("find HCL schemas in %q: %w", dir, err)
	}
	return found, nil
}

func schemaNames(realm *schema.Realm) string {
	names := make([]string, len(realm.Schemas))
	for i, s := range realm.Schemas {
		names[i] = fmt.Sprintf("%q", s.Name)
	}
	return "[" + strings.Join(names, ", ") + "]"
}

func scriptPaths(scripts map[string]*script) []string {
	paths := make([]string, 0, len(scripts))
	for p := range scripts {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	return paths
}
