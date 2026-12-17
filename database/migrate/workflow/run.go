package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/flanksource/clicky/task"
	"github.com/flanksource/sqlglot-go/database/history"
	"github.com/flanksource/sqlglot-go/database/migrate/csvdata"
	"github.com/flanksource/sqlglot-go/database/migrate/security"
	dbtarget "github.com/flanksource/sqlglot-go/database/target"
	"github.com/flanksource/sqlglot-go/internal/migrationprogress"
)

type RunOptions struct {
	SQLFiles        fs.FS
	Mode            string
	Target          dbtarget.OpenOptions
	Plan            Options
	Acks            []string
	ArtifactContent json.RawMessage
	LockTimeout     string
	AutoApprove     bool
	Progress        func(string)
}

type RunResult struct {
	Plan     *PlanResult `json:"plan,omitempty"`
	Mode     string      `json:"mode"`
	Hash     string      `json:"hash,omitempty"`
	Acks     []string    `json:"acks,omitempty"`
	Artifact any         `json:"artifact,omitempty"`
	Result   any         `json:"result,omitempty"`
	// Passwords are the files holding the passwords generated for new logins.
	Passwords []security.PasswordFile `json:"passwords,omitempty"`
}

func Execute(ctx context.Context, opts RunOptions, record *history.Record, t *task.Task) (payload RunResult, returnErr error) {
	ctx = migrationprogress.WithReporter(ctx, opts.Progress)
	defer func() {
		if returnErr != nil && ctx.Err() != nil && !errors.Is(returnErr, ctx.Err()) {
			returnErr = errors.Join(ctx.Err(), returnErr)
		}
	}()
	payload.Mode, payload.Acks = opts.Mode, opts.Acks
	if opts.Mode != "plan" && opts.Mode != "apply" {
		return payload, fmt.Errorf("unknown migration mode %q", opts.Mode)
	}
	if opts.AutoApprove && (opts.Mode != "apply" || len(opts.ArtifactContent) > 0 || opts.Plan.Source.Kind == "artifact" || len(opts.Acks) > 0) {
		return payload, fmt.Errorf("automatic acknowledgement requires applying a new plan")
	}
	if opts.Mode == "apply" && len(opts.ArtifactContent) == 0 && !opts.AutoApprove {
		return payload, fmt.Errorf("reviewed artifact is required for apply")
	}
	if opts.Mode == "plan" && (opts.Plan.Source.Kind == "artifact" || len(opts.ArtifactContent) > 0) {
		data := opts.ArtifactContent
		if opts.Plan.Source.Kind == "artifact" {
			data = []byte(opts.Plan.Source.Content)
		}
		plan, err := migrationprogress.Run(ctx, "Read saved migration plan", func(context.Context) (PlanResult, error) {
			return Review(data, opts.Target.Driver, opts.Target.Schema)
		})
		if err != nil {
			return payload, err
		}
		record.Dialect, record.Schemas = plan.Dialect, []string{plan.Schema}
		payload.Plan, payload.Artifact, payload.Hash = &plan, plan.Artifact, plan.Hash
		return payload, nil
	}
	timeout := 5 * time.Second
	if opts.LockTimeout != "" {
		var err error
		timeout, err = time.ParseDuration(opts.LockTimeout)
		if err != nil {
			return payload, err
		}
	}
	if timeout <= 0 {
		return payload, fmt.Errorf("lock timeout must be positive")
	}
	apply := ApplyOptions{SQLFiles: opts.SQLFiles, Acks: opts.Acks, Artifact: opts.ArtifactContent, LockTimeout: timeout}
	if opts.Mode == "apply" && len(apply.Artifact) > 0 {
		if err := Validate(apply); err != nil {
			return payload, err
		}
	}
	opts.Target.ReadOnly = opts.Mode != "apply"
	opts.Target.SQLServerLifetime = ctx
	conn, err := migrationprogress.Run(ctx, "Connect to migration target", func(ctx context.Context) (dbtarget.Connection, error) {
		return dbtarget.Open(ctx, opts.Target)
	})
	if err != nil {
		return payload, fmt.Errorf("connect to migration target %q: %w", history.Redact(opts.Target.DSN), err)
	}
	defer func() { returnErr = errors.Join(returnErr, conn.DB.Close()) }()
	record.Dialect, record.Schemas = conn.Dialect, []string{conn.Schema}
	planOpts := opts.Plan
	planOpts.Dialect, planOpts.Schema = conn.Dialect, conn.Schema
	if planOpts.CSV.Transform == (csvdata.TransformTarget{}) {
		planOpts.CSV.Transform = csvdata.TransformTarget{DSN: conn.DSN, Driver: conn.Dialect, Schema: conn.Schema}
	}
	var plan PlanResult
	if len(apply.Artifact) > 0 {
		plan, err = migrationprogress.Run(ctx, "Read saved migration plan", func(context.Context) (PlanResult, error) {
			return Review(apply.Artifact, conn.Dialect, conn.Schema)
		})
	} else {
		plan, err = Plan(ctx, conn.DB, planOpts)
	}
	if err != nil {
		return payload, err
	}
	payload.Plan, payload.Artifact, payload.Hash = &plan, plan.Artifact, plan.Hash
	if opts.Mode == "plan" {
		return payload, nil
	}
	if !plan.Applicable {
		return payload, fmt.Errorf("this plan is advisory and cannot be applied: %s", strings.Join(plan.Warnings, "; "))
	}
	if t != nil {
		t.SetDescription("Applying reviewed changes")
	}
	apply.Dialect, apply.Schema, apply.Artifact = conn.Dialect, conn.Schema, plan.Artifact
	if opts.AutoApprove {
		apply.Acks, payload.Acks = plan.Acks, plan.Acks
	}
	if plan.CSVPlan != nil {
		apply.CSV, err = resolveCSV(planOpts)
		if err != nil {
			return payload, err
		}
	} else if planOpts.CSV.Files != nil || planOpts.Source.Kind == "csv" {
		return payload, fmt.Errorf("CSV sources require a reviewed CSV artifact")
	}
	apply.PasswordGenerated = func(file security.PasswordFile) { payload.Passwords = append(payload.Passwords, file) }
	payload.Result, err = Apply(ctx, conn.DB, apply)
	return payload, err
}
