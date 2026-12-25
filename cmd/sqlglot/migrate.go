package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/api"
	"github.com/flanksource/clicky/entity"
	"github.com/flanksource/clicky/rpc"
	"github.com/flanksource/clicky/task"
	"github.com/flanksource/sqlglot-go/cmd/sqlglot/internal/csvsource"
	"github.com/flanksource/sqlglot-go/database/history"
	"github.com/flanksource/sqlglot-go/database/migrate/csvdata"
	"github.com/flanksource/sqlglot-go/database/migrate/dialect/postgres"
	"github.com/flanksource/sqlglot-go/database/migrate/security"
	"github.com/flanksource/sqlglot-go/database/migrate/workflow"
	"github.com/flanksource/sqlglot-go/database/operation"
	dbtarget "github.com/flanksource/sqlglot-go/database/target"
	"github.com/spf13/cobra"
)

type TargetOptions struct {
	DSN            string `json:"dsn" flag:"dsn" help:"Connection string or connection:// reference"`
	Driver         string `json:"driver,omitempty" flag:"driver" help:"Driver override, matching the connection"`
	Schema         string `json:"schema,omitempty" flag:"schema" help:"Schema (defaults to main, public or dbo)"`
	ConnectionsDir string `json:"connections-dir,omitempty" flag:"connections-dir" help:"Directory of named connections"`
	Run            string `json:"run,omitempty" flag:"run" help:"Unique run ID for history and task progress"`
	Parent         string `json:"parent,omitempty" flag:"parent" help:"Recorded parent run ID"`
}

func (o TargetOptions) open(ctx context.Context, readOnly bool) (dbtarget.Connection, error) {
	return dbtarget.Open(ctx, dbtarget.OpenOptions{DSN: o.DSN, Driver: o.Driver, Schema: o.Schema, ResolveConnection: connectionResolver(o.ConnectionsDir), ReadOnly: readOnly})
}

type MigrationOptions struct {
	TargetOptions
	SQLRoot               string            `json:"-" flag:"sql-root" help:"Project directory for SQL references when applying a saved plan (defaults to the discovered project, CLI only)"`
	Target                string            `json:"target,omitempty" flag:"target" help:"Target alias defined in .sqlglot-go.yaml"`
	Bundle                string            `json:"bundle,omitempty" flag:"bundle" help:"Directory containing HCL and SQL files (CLI only)"`
	CSVRoot               string            `json:"csv-root,omitempty" flag:"csv-root" help:"Directory containing CSV migration sources (CLI only)"`
	Country               []string          `json:"country,omitempty" flag:"-" help:"CSV country layer filter"`
	Environment           []string          `json:"env,omitempty" flag:"-" help:"CSV environment layer filter"`
	Layer                 []string          `json:"layer,omitempty" flag:"layer" split:"false" help:"Filter a CSV layer as NAME=FILTER (repeatable)"`
	LayerFilters          map[string]string `json:"layerFilters,omitempty" flag:"-"`
	CSVPhase              string            `json:"csvPhase,omitempty" flag:"csv-phase" help:"Select pre-rules or post-rules CSV tables (both by default)"`
	Stage                 string            `json:"stage,omitempty" flag:"stage" help:"Deployment stage defined in .sqlglot-go.yaml"`
	Params                []string          `json:"params,omitempty" flag:"param" split:"false" help:"SQL template parameter as name=value (repeatable)"`
	ForceStage            bool              `json:"forceStage,omitempty" flag:"force-stage" help:"Plan every script selected by the deployment stage"`
	Desired               string            `json:"desired,omitempty" flag:"desired" help:"Desired HCL or snapshot JSON file (CLI only)"`
	Output                string            `json:"out,omitempty" flag:"out" help:"Plan file to write (CLI only, default .sqlglot-go/plan.json)"`
	Paths                 []string          `json:"paths,omitempty" args:"true" split:"false" help:"SQL or HCL source files and directories (plan, apply -y) or a saved plan file (apply, review). CLI only"`
	Acks                  []string          `json:"ack,omitempty" flag:"ack" split:"false" help:"Acknowledged destructive change IDs, as listed in the plan's acks"`
	LockTimeout           string            `json:"lock-timeout,omitempty" flag:"lock-timeout" default:"5s" help:"Maximum migration lock wait"`
	Labels                []string          `json:"label,omitempty" flag:"label" split:"false" help:"Select by label as key=pattern, !key=pattern or ?key=pattern (allows an absent label). Replaces project select"`
	Variables             []string          `json:"var,omitempty" flag:"var" split:"false" help:"Bundle variable as name=HCL-literal"`
	Routines              string            `json:"routines,omitempty" flag:"routines" help:"Routine directory within the bundle"`
	Definitions           string            `json:"definitions,omitempty" flag:"definitions" help:"PostgreSQL definitions directory. Removing a function, view or trigger drops it when this bundle is its last owner"`
	BundleName            string            `json:"bundle-name,omitempty" flag:"bundle-name" help:"Stable bundle name for migration ownership (default: default)"`
	AllowEmptyDefinitions bool              `json:"allow-empty-definitions,omitempty" flag:"allow-empty-definitions" help:"Allow removal of recorded SQL definitions when --definitions is omitted or empty. Recorded tables and enums still require an HCL file"`
	AllowDrops            bool              `json:"allow-drops,omitempty" flag:"allow-drops" help:"Drop omitted columns of complete tables and, on PostgreSQL, omitted tables and enums last owned by this bundle"`
	CompleteSchema        bool              `json:"complete-schema,omitempty" flag:"complete-schema" help:"Include --allow-drops and drop all undeclared tables and enums, even those owned by other bundles"`
	Source                workflow.Source   `json:"source" flag:"-"`
	ArtifactContent       json.RawMessage   `json:"artifactContent,omitempty" flag:"-"`
	project               *workflow.Project
	sqlFiles              fs.FS
	csvProjectDir         string
	autoApprove           bool
	progress              func(string)
	resolve               dbtarget.ResolveConnection
	sourceMessages        io.Writer

	ShadowDatabaseURL string `json:"-" flag:"shadow-database-url" help:"Dedicated shadow database URL with the same PostgreSQL major version as the target (default: embedded)"`
}

// defaultPlanPath is where migrate plan writes its plan file without --out.
const defaultPlanPath = ".sqlglot-go/plan.json"

type PlanOutput struct {
	workflow.PlanResult
	savedPath string
}

// Pretty summarises what applying the plan does: a script plan as its plan
// file renders it, any other artifact as its steps.
func (p PlanOutput) Pretty() api.Text {
	if p.ScriptPlan != nil {
		out := p.ScriptPlan.Pretty()
		for _, ack := range p.Acks {
			out = out.NewLine().Append("  ! Review and pass --ack "+ack, "text-red-600")
		}
		return out
	}
	if p.CSVPlan != nil {
		return csvPlanSummary(p.CSVPlan, p.Acks)
	}
	out := clicky.Text("Plan for "+p.Dialect+" schema "+p.Schema, "font-bold")
	destructive := 0
	for _, step := range p.Steps {
		marker, style := "  + ", "text-green-600"
		if step.Destructive {
			destructive++
			marker, style = "  ! destructive ", "text-red-600"
		}
		out = out.NewLine().Append(marker, style).Append(strings.TrimSpace(step.SQL))
	}
	for _, change := range p.Changes {
		if change.Action == "drop" && change.Reason != "" {
			out = out.NewLine().Append("  ! ", "text-red-600").Append(change.Reason)
		}
		for _, rebuild := range change.Rebuilds {
			out = out.NewLine().Append("  ~ ", "text-blue-600").Append(rebuild.Reason)
		}
	}
	for _, unit := range p.Units {
		for _, check := range unit.Preconditions {
			out = out.NewLine().Append("  ? checked first: ", "text-blue-600").Append(check.Message)
		}
	}
	for _, change := range p.Preserved {
		out = out.NewLine().Append("  - left alone: ", "text-muted").Append(change.ID)
	}
	for _, warning := range p.Warnings {
		out = out.NewLine().Append("  ! ", "text-yellow-600").Append(warning)
	}
	if !p.Applicable {
		out = out.NewLine().Append("This plan is advisory and cannot be applied.", "text-yellow-600")
	}
	return out.NewLine().Append(fmt.Sprintf("Plan: %d steps (%d destructive).", len(p.Steps), destructive), "font-bold")
}

// ApplyOutput is an apply's result, with the files of the passwords it generated.
type ApplyOutput struct {
	Value     any
	Passwords []security.PasswordFile
}

func (o ApplyOutput) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(o.Value)
	if err != nil || len(o.Passwords) == 0 {
		return data, err
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	fields["passwords"] = o.Passwords
	return json.Marshal(fields)
}

func (o ApplyOutput) Pretty() api.Text {
	data, err := json.MarshalIndent(o, "", "  ")
	if err != nil {
		panic(err)
	}
	return clicky.Text(string(data))
}

func newMigrationPlanCommand() *cobra.Command {
	parent := &cobra.Command{Use: "migrate"}
	cmd := clicky.AddNamedCommandWithContext("plan", parent, MigrationOptions{}, func(ctx context.Context, opts MigrationOptions) (PlanOutput, error) {
		if terminal, ok := ctx.Value(migrationTerminalKey{}).(migrationTerminal); ok {
			return PlanOutput{}, runMigrationTerminal(ctx, terminal, opts)
		}
		opts, err := migrationInput(ctx, opts, pathsAreSources)
		if err != nil {
			return PlanOutput{}, err
		}
		payload, err := migrateRun(ctx, opts, "plan")
		if err != nil {
			return PlanOutput{}, err
		}
		output := PlanOutput{PlanResult: *payload.Plan}
		if _, served := rpc.RequestFromContext(ctx); !served {
			path := cmp.Or(opts.Output, defaultPlanPath)
			if err := writePlanFile(path, payload.Plan.Original); err != nil {
				return PlanOutput{}, err
			}
			output.savedPath = path
		}
		return output, nil
	})
	cmd.Short = "Plan a migration into a plan file without changing the database"
	cmd.Long = migrationPlanHelp
	jsonCLICommand(cmd, true)
	addMigrationTerminal(cmd)
	return cmd
}

func newMigrationApplyCommand() *cobra.Command {
	parent := &cobra.Command{Use: "migrate"}
	var yes bool
	cmd := clicky.AddNamedCommandWithContext("apply", parent, MigrationOptions{}, func(ctx context.Context, opts MigrationOptions) (ApplyOutput, error) {
		role := pathIsApplyPlanFile
		if _, served := rpc.RequestFromContext(ctx); yes && !served {
			if opts.Output != "" || len(opts.Acks) > 0 {
				return ApplyOutput{}, fmt.Errorf("--yes cannot be combined with --out or --ack")
			}
			role, opts.autoApprove = pathsAreSources, true
		}
		opts, err := migrationInput(ctx, opts, role)
		if err != nil {
			return ApplyOutput{}, err
		}
		if opts.autoApprove && opts.project == nil && opts.Source.Kind == "" && opts.CSVRoot == "" && opts.Bundle == "" {
			return ApplyOutput{}, fmt.Errorf("--yes requires a migration source or a project with migration mappings")
		}
		if !opts.autoApprove && len(opts.ArtifactContent) == 0 {
			return ApplyOutput{}, fmt.Errorf("a plan file is required: sqlglot migrate apply %s", defaultPlanPath)
		}
		payload, err := migrateRun(ctx, opts, "apply")
		for _, file := range payload.Passwords {
			if _, printErr := fmt.Fprintf(os.Stderr, "Generated the password of login %q: %s\n", file.Login, file.Path); printErr != nil {
				err = errors.Join(err, printErr)
			}
		}
		return ApplyOutput{Value: payload.Result, Passwords: payload.Passwords}, err
	})
	cmd.Short = "Apply a saved plan or plan and apply directly with --yes"
	cmd.Long = migrationApplyHelp
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Plan and apply immediately, acknowledging all planned destructive changes (CLI only)")
	jsonCLICommand(cmd, true)
	return cmd
}

func newMigrationReviewCommand() *cobra.Command {
	parent := &cobra.Command{Use: "migrate"}
	cmd := clicky.AddNamedCommandWithContext("review", parent, MigrationOptions{}, func(ctx context.Context, opts MigrationOptions) (PlanOutput, error) {
		opts, err := migrationInput(ctx, opts, pathIsPlanFile)
		if err != nil {
			return PlanOutput{}, err
		}
		if len(opts.ArtifactContent) == 0 {
			return PlanOutput{}, fmt.Errorf("a plan file is required: sqlglot migrate review %s", defaultPlanPath)
		}
		plan, err := workflow.Review(opts.ArtifactContent, opts.Driver, opts.Schema)
		return PlanOutput{PlanResult: plan}, err
	})
	cmd.Short = "Review a plan file without opening a database"
	cmd.Long = migrationReviewHelp
	jsonCLICommand(cmd, false)
	return cmd
}

// pathRole is what a migrate command reads its positional paths as.
type pathRole int

const (
	// pathsAreSources: migrate plan's SQL and HCL files and directories.
	pathsAreSources pathRole = iota
	// pathIsPlanFile: review reads only the plan file.
	pathIsPlanFile
	// pathIsApplyPlanFile: apply can also reopen the reviewed CSV source root.
	pathIsApplyPlanFile
)

func migrationInput(ctx context.Context, opts MigrationOptions, role pathRole) (MigrationOptions, error) {
	if request, ok := rpc.RequestFromContext(ctx); ok {
		if err := decodeRequest(request, &opts); err != nil {
			return opts, err
		}
		if err := validateStage(opts, role); err != nil {
			return opts, entity.NewStatusError(http.StatusBadRequest, "invalid_input", err.Error())
		}
		if opts.SQLRoot != "" || opts.Bundle != "" || opts.CSVRoot != "" || opts.Desired != "" || len(opts.Paths) > 0 || opts.Output != "" || opts.ConnectionsDir != "" {
			return opts, entity.NewStatusError(http.StatusBadRequest, "invalid_input", "HTTP requests require uploaded content, not server paths")
		}
		if opts.DSN != "" && opts.Target != "" {
			return opts, entity.NewStatusError(http.StatusBadRequest, "invalid_input", "select either --dsn or --target")
		}
		err := loadHTTPMigrationProject(&opts, role, request)
		return opts, err
	}
	if err := validateStage(opts, role); err != nil {
		return opts, err
	}
	if opts.DSN != "" && opts.Target != "" {
		return opts, fmt.Errorf("select either --dsn or --target")
	}
	sources := 0
	for _, set := range []bool{opts.CSVRoot != "", opts.Bundle != "", opts.Desired != "", role == pathsAreSources && len(opts.Paths) > 0} {
		if set {
			sources++
		}
	}
	if sources > 1 {
		return opts, fmt.Errorf("select exactly one migration source: source paths, --bundle, --desired or --csv-root")
	}
	if role != pathsAreSources && (opts.Bundle != "" || opts.Desired != "" || (opts.CSVRoot != "" && role != pathIsApplyPlanFile)) {
		return opts, fmt.Errorf("apply and review read their sources from the plan file; pass only the plan file")
	}
	if role != pathsAreSources && len(opts.Labels) > 0 {
		return opts, fmt.Errorf("--label selects sources when planning; a plan file already holds its selection")
	}
	if role != pathsAreSources && len(opts.Paths) > 1 {
		return opts, fmt.Errorf("expected one plan file, got %d paths", len(opts.Paths))
	}
	if role != pathsAreSources && len(opts.Paths) == 1 {
		data, err := os.ReadFile(opts.Paths[0])
		if err != nil {
			return opts, err
		}
		opts.ArtifactContent = data
	}
	if opts.SQLRoot != "" && role != pathIsApplyPlanFile {
		return opts, fmt.Errorf("--sql-root requires a saved SQL plan to apply")
	}
	if err := loadCLIMigrationProject(&opts, role); err != nil || opts.project != nil {
		return opts, err
	}
	if role == pathsAreSources && len(opts.Paths) > 0 && opts.CSVRoot == "" {
		files, err := readBundleSources(opts.Paths, cmp.Or(opts.sourceMessages, io.Writer(os.Stderr)))
		if err != nil {
			return opts, err
		}
		opts.Source = workflow.Source{Kind: "bundle", Files: files}
	}
	if opts.Desired != "" {
		data, err := os.ReadFile(opts.Desired)
		if err != nil {
			return opts, err
		}
		opts.Source = workflow.Source{Kind: "hcl", Content: string(data)}
		if json.Valid(data) {
			opts.Source.Kind = "snapshot"
		}
	}
	return opts, nil
}

func validateStage(opts MigrationOptions, role pathRole) error {
	if opts.Stage == "" && (len(opts.Params) > 0 || opts.ForceStage) {
		return fmt.Errorf("--param and --force-stage require --stage")
	}
	if opts.Stage != "" && (role != pathsAreSources || opts.CSVRoot != "" || opts.Desired != "" ||
		opts.Source.Kind == "csv" || opts.Source.Kind == "artifact") {
		return fmt.Errorf("--stage selects a project deployment stage when planning")
	}
	return nil
}

func stageParams(args []string) (map[string]string, error) {
	params := make(map[string]string, len(args))
	for _, arg := range args {
		name, value, ok := strings.Cut(arg, "=")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("--param requires name=value")
		}
		if _, exists := params[name]; exists {
			return nil, fmt.Errorf("duplicate stage parameter %q", name)
		}
		params[name] = value
	}
	return params, nil
}

func migrateRun(ctx context.Context, opts MigrationOptions, mode string) (_ workflow.RunResult, returnErr error) {
	ctx, closeShadow := postgres.ShadowSession(ctx, opts.ShadowDatabaseURL)
	defer func() { returnErr = errors.Join(returnErr, closeShadow()) }()
	return withHistory(func(store *history.Store) (workflow.RunResult, error) {
		return operation.Run(ctx, operation.Options{Run: opts.Run, Parent: opts.Parent, Kind: history.KindMigration, Target: opts.DSN, Name: "Migration " + mode, Store: store, NoRender: opts.progress != nil}, func(ctx context.Context, record *history.Record, t *task.Task) (result workflow.RunResult, returnErr error) {
			params, err := stageParams(opts.Params)
			if err != nil {
				return workflow.RunResult{}, err
			}
			plan := workflow.Options{Source: opts.Source, Project: opts.project, Labels: opts.Labels, Variables: opts.Variables,
				BundleName: opts.BundleName, AllowEmptyDefinitions: opts.AllowEmptyDefinitions, CompleteSchema: opts.CompleteSchema,
				Routines: opts.Routines, Definitions: opts.Definitions, AllowDrops: opts.AllowDrops, Stage: opts.Stage, Params: params, ForceStage: opts.ForceStage}
			filters, err := migrationLayerFilters(opts)
			if err != nil {
				return workflow.RunResult{}, err
			}
			plan.CSV = csvdata.Options{Filters: filters, Phase: opts.CSVPhase}
			if mode == "plan" && opts.progress != nil {
				plan.CSV.PreviewRows = 20
			}
			if opts.CSVRoot != "" {
				openRoot := os.OpenRoot
				if opts.csvProjectDir != "" {
					projectRoot, err := os.OpenRoot(opts.csvProjectDir)
					if err != nil {
						return workflow.RunResult{}, err
					}
					defer func() { returnErr = errors.Join(returnErr, projectRoot.Close()) }()
					openRoot = projectRoot.OpenRoot
				}
				root, err := openRoot(filepath.FromSlash(opts.CSVRoot))
				if err != nil {
					return workflow.RunResult{}, err
				}
				defer func() { returnErr = errors.Join(returnErr, root.Close()) }()
				plan.CSV.Files = csvsource.Directory(root)
			} else if opts.Source.Kind != "csv" && (len(filters) != 0 || opts.CSVPhase != "") {
				return workflow.RunResult{}, fmt.Errorf("layer filters and phase require a CSV migration source")
			}
			if opts.Bundle != "" && opts.project == nil {
				root, err := os.OpenRoot(opts.Bundle)
				if err != nil {
					return workflow.RunResult{}, err
				}
				defer func() { returnErr = errors.Join(returnErr, root.Close()) }()
				plan.Bundle = root.FS()
			}
			resolve := opts.resolve
			if resolve == nil {
				resolve = connectionResolver(opts.ConnectionsDir)
			}
			sqlFiles := opts.sqlFiles
			if mode == "apply" && opts.SQLRoot != "" {
				root, err := os.OpenRoot(opts.SQLRoot)
				if err != nil {
					return workflow.RunResult{}, err
				}
				defer func() { returnErr = errors.Join(returnErr, root.Close()) }()
				sqlFiles = root.FS()
			}
			return workflow.Execute(ctx, workflow.RunOptions{
				SQLFiles: sqlFiles,
				Mode:     mode, Target: dbtarget.OpenOptions{DSN: opts.DSN, Driver: opts.Driver, Schema: opts.Schema, ResolveConnection: resolve},
				Plan: plan, Acks: opts.Acks, ArtifactContent: opts.ArtifactContent, LockTimeout: opts.LockTimeout, AutoApprove: opts.autoApprove, Progress: opts.progress,
			}, record, t)
		})
	})
}

func migrationLayerFilters(opts MigrationOptions) (map[string]string, error) {
	result := make(map[string]string, len(opts.LayerFilters))
	for name, expression := range opts.LayerFilters {
		result[name] = expression
	}
	inputs := append([]string{}, opts.Layer...)
	for _, expression := range opts.Country {
		inputs = append(inputs, "country="+expression)
	}
	for _, expression := range opts.Environment {
		inputs = append(inputs, "env="+expression)
	}
	for _, input := range inputs {
		name, expression, ok := strings.Cut(input, "=")
		if !ok || name == "" || expression == "" {
			return nil, fmt.Errorf("CSV layer filters require name=values")
		}
		if _, exists := result[name]; exists {
			return nil, fmt.Errorf("duplicate CSV layer filter %q", name)
		}
		result[name] = expression
	}
	return result, nil
}

// writePlanFile writes data to path, creating its directory, and refuses a
// path whose final element escapes that directory.
func writePlanFile(path string, data []byte) (returnErr error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("create plan file directory: %w", err)
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, root.Close()) }()
	return root.WriteFile(filepath.Base(path), data, 0600)
}
