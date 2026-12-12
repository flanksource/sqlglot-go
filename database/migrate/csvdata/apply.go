package csvdata

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/sqlglot-go/internal/migrationprogress"
	nativesql "github.com/flanksource/sqlglot-go/migrate/sqlserver"
	mssql "github.com/microsoft/go-mssqldb"
)

type Options struct {
	Files   fs.FS
	Schema  string
	Filters map[string]string
	Phase   string
	// Transform is the target handed to transformers declared in AS.csv.yaml.
	Transform TransformTarget
	// TransformOptions are run-time options for every transformer; they
	// override the options AS.csv.yaml declares.
	TransformOptions map[string]string
	// PreviewRows limits the in-memory row previews per action and table. Zero disables them.
	PreviewRows int
}

type ApplyOptions struct {
	Options
	Artifact    Artifact
	Hash        string
	Acks        []string
	LockTimeout time.Duration
	Progress    func(string)
}

func Plan(ctx context.Context, db *sql.DB, options Options) (_ Artifact, returnErr error) {
	input, err := migrationprogress.Run(ctx, "Load CSV sources", func(ctx context.Context) (Bundle, error) {
		return Load(ctx, options)
	})
	if err != nil {
		return Artifact{}, fmt.Errorf("load CSV migration sources: %w", err)
	}
	input, err = pickTables(ctx, input, options.Phase)
	if err != nil {
		return Artifact{}, err
	}
	registerTableQueue(ctx, Artifact{Files: input.Files, Phase: options.Phase})
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return Artifact{}, fmt.Errorf("begin CSV planning transaction: %w", err)
	}
	defer rollback(tx, &returnErr)
	artifact, works, err := inspect(ctx, tx, input, options, nil)
	if err != nil {
		return Artifact{}, err
	}
	if artifact.tableRollback() {
		for _, phase := range []string{"pre-rules", "post-rules"} {
			var selected []tableWork
			for _, work := range works {
				if work.plan.Phase == phase {
					selected = append(selected, work)
				}
			}
			if _, err := tableApplyOrder(selected); err != nil {
				return Artifact{}, err
			}
		}
	}
	return artifact, tx.Rollback()
}

func inspect(ctx context.Context, tx *sql.Tx, input Bundle, options Options, tasks tableTasks) (_ Artifact, _ []tableWork, returnErr error) {
	label := "Compare CSV tables"
	if tasks != nil {
		label = "Recheck CSV tables"
	}
	comparison, finish := migrationprogress.Start(ctx, label)
	defer func() { finish(returnErr) }()
	artifact := Artifact{Kind: ArtifactKind, Version: 1, Schema: options.Schema, Phase: options.Phase, Source: input.Hash,
		SelectedTables: input.selectedTables, Unmatched: input.Unmatched, Filters: input.Filters, Files: []File{}, Tables: []TablePlan{}, RollbackOptions: input.rollbackOptions}
	var target string
	if err := tx.QueryRowContext(comparison, `SELECT DB_NAME(),CONCAT(CONVERT(nvarchar(128),SERVERPROPERTY('ServerName')),N'/',DB_ID(),N'/',d.create_date)
FROM sys.databases d WHERE d.database_id=DB_ID()`).Scan(&artifact.Database, &target); err != nil {
		return artifact, nil, fmt.Errorf("inspect CSV migration target identity: %w", err)
	}
	artifact.Target = digest([]byte(target))
	byTable := map[string][]File{}
	phases := map[string]string{}
	for _, file := range input.Files {
		if previous, ok := phases[file.Table]; ok && previous != file.settings.Phase {
			return artifact, nil, fmt.Errorf("%s: all sources must agree on phase", file.Table)
		}
		phases[file.Table] = file.settings.Phase
		if options.Phase != "" && options.Phase != file.settings.Phase {
			continue
		}
		public := file
		public.contents = nil
		artifact.Files = append(artifact.Files, public)
		byTable[file.Table] = append(byTable[file.Table], file)
	}
	var works []tableWork
	physicalTables := map[int]bool{}
	for i, name := range sortedKeys(byTable) {
		migrationprogress.Update(comparison, "", i, len(byTable))
		work, err := tasks.inspect(ctx, name, func(ctx context.Context) (tableWork, error) {
			work, err := prepareTable(ctx, tx, name, byTable[name], input.snapshots[name], input.tableFilters[name])
			if err != nil {
				return work, err
			}
			if physicalTables[work.meta.Object] {
				return work, fmt.Errorf("%s: multiple routes target the same SQL Server table", name)
			}
			work.previewLimit = options.PreviewRows
			err = work.inspect(ctx, tx)
			if err == nil {
				migrationprogress.Update(ctx, "Source rows "+migrationprogress.FormatCount(len(work.rows)), 0, 0)
			}
			return work, err
		})
		if err != nil {
			return artifact, nil, err
		}
		physicalTables[work.meta.Object] = true
		if len(work.previews) != 0 {
			if artifact.RowPreviews == nil {
				artifact.RowPreviews = map[string][]RowPreview{}
			}
			artifact.RowPreviews[work.plan.Table] = work.previews
		}
		works = append(works, work)
		artifact.Tables = append(artifact.Tables, work.plan)
	}
	migrationprogress.Update(comparison, "", len(byTable), len(byTable))
	artifact.Hash = artifact.fingerprint()
	return artifact, works, nil
}

func (w *tableWork) inspect(ctx context.Context, tx *sql.Tx) error {
	if err := w.stageForReview(ctx, tx); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DROP TABLE "+staging)
	return err
}

func (w *tableWork) stageForReview(ctx context.Context, tx *sql.Tx) error {
	if err := w.stage(ctx, tx); err != nil {
		return err
	}
	if err := w.checkFilter(ctx, tx); err != nil {
		return err
	}
	migrationprogress.Update(ctx, "Match staged rows", 0, 0)
	return w.observe(ctx, tx)
}

func Apply(ctx context.Context, db *sql.DB, request ApplyOptions) ([]TablePlan, error) {
	ctx = migrationprogress.WithReporter(ctx, request.Progress)
	if err := request.Artifact.Validate(request.Hash, request.Acks); err != nil {
		return nil, err
	}
	if request.Schema != request.Artifact.Schema || request.Phase != request.Artifact.Phase {
		return nil, fmt.Errorf("CSV artifact scope does not match request")
	}
	if request.LockTimeout < 0 || request.LockTimeout > math.MaxInt32*time.Millisecond {
		return nil, fmt.Errorf("invalid CSV lock timeout")
	}
	registerTableQueue(ctx, request.Artifact)
	input, err := migrationprogress.Run(ctx, "Check reviewed CSV sources", func(ctx context.Context) (Bundle, error) {
		input, err := Load(ctx, request.Options)
		if err != nil {
			return input, err
		}
		if input.Hash != request.Artifact.Source || !reflect.DeepEqual(input.Filters, request.Artifact.Filters) {
			return input, fmt.Errorf("CSV inputs or filters changed; generate a fresh preview")
		}
		if !reflect.DeepEqual(input.rollbackOptions, request.Artifact.RollbackOptions) {
			return input, fmt.Errorf("CSV rollback options changed; generate a fresh preview")
		}
		return input.selectTables(request.Artifact.SelectedTables, request.Phase)
	})
	if err != nil {
		return nil, err
	}
	queued := request.Artifact
	queued.Files = input.Files
	registerTableQueue(ctx, queued)
	var results []TablePlan
	for _, phase := range []string{"pre-rules", "post-rules"} {
		if request.Phase != "" && request.Phase != phase {
			continue
		}
		if len(request.Artifact.SelectedTables) > 0 && !slices.ContainsFunc(request.Artifact.Tables, func(table TablePlan) bool { return table.Phase == phase }) {
			continue
		}
		committed, err := migrationprogress.Run(ctx, "Apply CSV phase "+phase, func(ctx context.Context) (_ []TablePlan, err error) {
			tasks := tableTasks{}
			defer func() { tasks.finishPending(err) }()
			if request.Artifact.tableRollback() {
				return applyTables(ctx, db, request, input, phase, tasks)
			}
			if err := applyPhase(ctx, db, request, input, phase, tasks); err != nil {
				return nil, err
			}
			return request.Artifact.tablesForPhase(phase), nil
		})
		results = append(results, committed...)
		if err != nil {
			if request.Artifact.tableRollback() {
				err = reportCSVFailure(results, err)
			}
			return results, err
		}
	}
	return results, nil
}

func applyPhase(ctx context.Context, db *sql.DB, request ApplyOptions, input Bundle, phase string, tasks tableTasks) (returnErr error) {
	migrationprogress.Update(ctx, "Acquiring CSV migration lock", 0, 0)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer rollback(tx, &returnErr)
	var status int
	err = tx.QueryRowContext(ctx, `DECLARE @status int;
EXEC @status=sys.sp_getapplock @Resource=@p1,@LockMode='Exclusive',@LockOwner='Transaction',@LockTimeout=@p2;
SELECT @status`, nativesql.LockResource, request.LockTimeout.Milliseconds()).Scan(&status)
	if err != nil {
		return err
	}
	if status < 0 {
		return fmt.Errorf("CSV migration lock returned %d", status)
	}
	works, err := inspectReviewedPhase(ctx, tx, request, input, phase, tasks)
	if err != nil {
		return err
	}
	if err := executeWork(tx, works, tasks); err != nil {
		return err
	}
	migrationprogress.Update(ctx, "Committing CSV phase "+phase, 0, 0)
	return tx.Commit()
}

func inspectReviewedPhase(ctx context.Context, tx *sql.Tx, request ApplyOptions, input Bundle, phase string, tasks tableTasks) ([]tableWork, error) {
	options := request.Options
	options.Phase = phase
	options.PreviewRows = 0
	actual, works, err := inspect(ctx, tx, input, options, tasks)
	if err != nil {
		return nil, err
	}
	if actual.Target != request.Artifact.Target || !slices.Equal(actual.Tables, request.Artifact.tablesForPhase(phase)) {
		return nil, fmt.Errorf("CSV target, schema, or row state changed in %s; generate a fresh preview", phase)
	}
	return works, nil
}

func rollback(tx *sql.Tx, cause *error) {
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		*cause = errors.Join(*cause, err)
	}
}

func executeWork(tx *sql.Tx, works []tableWork, tasks tableTasks) error {
	writes, err := workOrder(works, false)
	if err != nil {
		return err
	}
	deletes, err := workOrder(works, true)
	if err != nil {
		return err
	}
	for _, batch := range []struct {
		works    []tableWork
		deleting bool
	}{{works: writes}, {works: deletes, deleting: true}} {
		for _, work := range batch.works {
			name := work.plan.Table
			ctx := tasks[name].ctx
			trackTableWork(ctx, work)
			if err := work.execute(ctx, tx, batch.deleting); err != nil {
				tasks.finish(name, err)
				return err
			}
		}
	}
	return nil
}

func workOrder(works []tableWork, deletes bool) ([]tableWork, error) {
	tables := map[string]*tableWork{}
	for i := range works {
		w := &works[i]
		if deletes && w.plan.ExplicitDeletes+w.plan.SnapshotDeletes > 0 || !deletes && w.plan.Inserts+w.plan.Updates > 0 {
			tables[w.meta.Name] = w
		}
	}
	dependencies := map[string][]string{}
	for name, work := range tables {
		for _, relation := range work.meta.Relations {
			if !deletes && relation.Child == name && relation.Parent != name && tables[relation.Parent] != nil {
				dependencies[name] = append(dependencies[name], relation.Parent)
			}
			if deletes && relation.Parent == name && relation.Child != name && tables[relation.Child] != nil {
				dependencies[name] = append(dependencies[name], relation.Child)
			}
		}
	}
	return orderByDependencies(tables, dependencies)
}

func (w tableWork) execute(ctx context.Context, tx *sql.Tx, deleting bool) error {
	if err := w.stage(ctx, tx); err != nil {
		return err
	}
	if deleting && w.snapshot {
		if err := w.stageOmissions(ctx, tx); err != nil {
			return err
		}
	}
	if err := w.executeStaged(ctx, tx, deleting); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DROP TABLE "+staging)
	return err
}

func (w tableWork) executeStaged(ctx context.Context, tx *sql.Tx, deleting bool) error {
	groups := map[string][]change{}
	for _, change := range w.changes {
		if (change.action == "delete") != deleting {
			continue
		}
		group := change.action + "\x00" + strings.Join(change.fields, "\x00")
		groups[group] = append(groups[group], change)
	}
	total := w.plan.Inserts + w.plan.Updates
	label := "Write rows"
	if deleting {
		total = w.plan.ExplicitDeletes + w.plan.SnapshotDeletes
		label = "Delete rows"
	}
	completed := 0
	migrationprogress.Update(ctx, label, 0, total)
	for _, group := range sortedKeys(groups) {
		for batch := range slices.Chunk(groups[group], 1000) {
			if err := w.executeBatch(ctx, tx, batch); err != nil {
				return err
			}
			completed += len(batch)
			migrationprogress.Update(ctx, label, completed, total)
		}
	}
	return nil
}

func (w tableWork) executeBatch(ctx context.Context, tx *sql.Tx, batch []change) error {
	first := batch[0]
	table := qualified(w.meta.Name)
	fields := quoted(first.fields)
	where := " WHERE s." + recordID + " IN (" + parameters(len(batch)) + ")"
	join := " FROM " + w.filter.target(w.meta.Name) + " AS t JOIN " + staging + " AS s ON " + keyJoin(w.key)
	var query string
	switch first.action {
	case "delete":
		query = "DELETE t" + join + where
	case "update":
		assign := make([]string, len(fields))
		for i, field := range fields {
			assign[i] = "t." + field + "=s." + field
		}
		query = "UPDATE t SET " + strings.Join(assign, ",") + join + where
	case "insert":
		query = "INSERT INTO " + table + " (" + strings.Join(fields, ",") + ") SELECT " + strings.Join(fields, ",") + " FROM " + staging + " AS s" + where
	default:
		return fmt.Errorf("unknown CSV action %q", first.action)
	}
	args := make([]any, len(batch))
	for i, change := range batch {
		args[i] = change.record
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return &tableWriteError{table: w.meta.Name, action: first.action, cause: err}
	}
	count, err := result.RowsAffected()
	if err != nil || count != int64(len(batch)) {
		return fmt.Errorf("%s: CSV %s affected %d rows, expected %d", w.meta.Name, first.action, count, len(batch))
	}
	return nil
}

func databaseError(err error) string {
	var dbErr mssql.Error
	if errors.As(err, &dbErr) {
		return fmt.Sprintf("SQL Server error %d", dbErr.Number)
	}
	return fmt.Sprintf("%T", err)
}
