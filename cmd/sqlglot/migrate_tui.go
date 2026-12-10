package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/entity"
	"github.com/flanksource/sqlglot-go/cmd/sqlglot/internal/migrationtui"
	"github.com/flanksource/sqlglot-go/database/history"
	dbtarget "github.com/flanksource/sqlglot-go/database/target"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type migrationTerminalKey struct{}

type migrationTerminal struct {
	input   io.Reader
	output  io.Writer
	noColor bool
}

func addMigrationTerminal(cmd *cobra.Command) {
	var interactive bool
	cmd.Flags().BoolVarP(&interactive, "tui", "i", false, "Review and apply the plan interactively in a terminal")
	run := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if !interactive {
			return run(cmd, args)
		}
		input, output := cmd.InOrStdin(), cmd.OutOrStdout()
		if !isMigrationTerminal(input) || !isMigrationTerminal(output) {
			return fmt.Errorf("--tui requires a terminal for both input and output")
		}
		noColor, err := cmd.Root().PersistentFlags().GetBool("no-color")
		if err != nil {
			return err
		}
		format := clicky.FormatOptions{NoColor: noColor}
		format.ResolveNoColor()
		ctx := context.WithValue(cmd.Context(), migrationTerminalKey{}, migrationTerminal{input, output, format.NoColor})
		_, err = entity.GetContextDataFunc(cmd)(ctx, cliFlagValues(cmd), args)
		return err
	}
}

func isMigrationTerminal(stream any) bool {
	file, ok := stream.(interface{ Fd() uintptr })
	return ok && term.IsTerminal(int(file.Fd()))
}

func runMigrationTerminal(ctx context.Context, terminal migrationTerminal, opts MigrationOptions) error {
	if opts.Target != "" && opts.DSN != "" {
		return fmt.Errorf("select either --dsn or --target")
	}
	out := cmp.Or(opts.Output, defaultPlanPath)
	options := migrationtui.Options{
		Input: terminal.input, Output: terminal.output, NoColor: terminal.noColor, PlanPath: out,
		Target:  migrationtui.Target{Alias: opts.Target, DSN: opts.DSN, Label: cmp.Or(opts.Target, history.Redact(opts.DSN))},
		Targets: func() ([]migrationtui.Target, error) { return migrationTargets(opts) },
	}
	nextRun := opts.Run
	options.Plan = func(ctx context.Context, target migrationtui.Target, progress func(string)) (migrationtui.Plan, error) {
		run := cmp.Or(nextRun, uuid.NewString())
		nextRun = ""
		return planForTerminal(ctx, terminalPlanOptions{MigrationOptions: opts, target: target, run: run, path: out, progress: progress})
	}
	return migrationtui.Run(ctx, options)
}

type terminalPlanOptions struct {
	MigrationOptions
	target    migrationtui.Target
	run, path string
	progress  func(string)
}

func planForTerminal(ctx context.Context, input terminalPlanOptions) (migrationtui.Plan, error) {
	opts := input.MigrationOptions
	var messages bytes.Buffer
	opts.DSN, opts.Target, opts.Run = input.target.DSN, input.target.Alias, input.run
	opts.sourceMessages, opts.progress = &messages, input.progress
	input.progress("Loading migration sources")
	resolved, err := migrationInput(ctx, opts, pathsAreSources)
	if err != nil {
		return migrationtui.Plan{}, err
	}
	target, err := pinMigrationTarget(ctx, &resolved)
	if err != nil {
		return migrationtui.Plan{}, err
	}
	if input.target.Alias != "" {
		target = input.target.Alias + " · " + target
	}
	result, err := migrateRun(ctx, resolved, "plan")
	if err != nil {
		return migrationtui.Plan{}, err
	}
	if err := writePlanFile(input.path, result.Plan.Original); err != nil {
		return migrationtui.Plan{}, err
	}
	if diagnostic := strings.TrimSpace(messages.String()); diagnostic != "" {
		result.Plan.Warnings = append(result.Plan.Warnings, diagnostic)
	}
	// The apply invocation uses the reviewed bytes and the resolved target, even
	// if someone changes the saved file or the named connection during review.
	resolved.ArtifactContent, resolved.Parent, resolved.Run = result.Plan.Original, input.run, ""
	return migrationtui.Plan{
		Result: *result.Plan, Target: target,
		Apply: func(ctx context.Context, ack []string, progress func(string)) (any, error) {
			options := resolved
			options.Acks, options.progress = ack, progress
			applied, err := migrateRun(ctx, options, "apply")
			return applied.Result, err
		},
	}, nil
}

func pinMigrationTarget(ctx context.Context, opts *MigrationOptions) (string, error) {
	if !strings.HasPrefix(opts.DSN, dbtarget.ConnectionPrefix) {
		return history.Redact(opts.DSN), nil
	}
	dsn, err := connectionResolver(opts.ConnectionsDir)(ctx, opts.DSN)
	if err != nil {
		return "", err
	}
	opts.resolve = func(context.Context, string) (string, error) { return dsn, nil }
	return opts.DSN + " → " + history.Redact(dsn), nil
}

func migrationTargets(opts MigrationOptions) ([]migrationtui.Target, error) {
	project, err := terminalMigrationProject(opts)
	if err != nil {
		return nil, err
	}
	var targets []migrationtui.Target
	if project != nil {
		for _, alias := range slices.Sorted(maps.Keys(project.config.Connections)) {
			targets = append(targets, migrationtui.Target{Alias: alias, Label: alias + "  ·  project target"})
		}
	}
	connections, err := listConnections(ConnectionListOptions{Dir: opts.ConnectionsDir})
	if err != nil {
		return nil, err
	}
	for _, connection := range connections {
		switch connection.Type {
		case "sqlite", "postgres", "sql_server":
			if len(connection.Warnings) != 0 {
				continue
			}
			name := connection.Name
			if connection.Namespace != "" {
				name = connection.Namespace + "/" + name
			}
			dsn := dbtarget.ConnectionPrefix + name
			targets = append(targets, migrationtui.Target{DSN: dsn, Label: dsn + "  ·  " + connection.Type})
		}
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("no migration connections found; add a named connection or pass --dsn")
	}
	return targets, nil
}

func terminalMigrationProject(opts MigrationOptions) (*localMigrationProject, error) {
	dir, err := explicitMigrationDirectory(opts)
	if err != nil {
		return nil, err
	}
	if dir != "" {
		project, err := readLocalMigrationProject(dir)
		if project != nil || err != nil {
			return project, err
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	return discoverMigrationProject(cwd)
}
