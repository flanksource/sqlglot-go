package main

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"

	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/api"
	"github.com/flanksource/sqlglot-go/sqlglot"
	"github.com/golang-sql/sqlexp"
	mssql "github.com/microsoft/go-mssqldb"
	"github.com/spf13/cobra"
)

//go:embed help/exec.md
var execHelp string

// ExecOutput is what a script returned, batch by batch.
type ExecOutput struct {
	Batches []ExecBatch `json:"batches"`
}

type ExecBatch struct {
	Index      int             `json:"index"`
	ResultSets []ExecResultSet `json:"resultSets,omitempty"`
	// Messages are SQL Server's PRINT and low-severity RAISERROR texts.
	Messages []string `json:"messages,omitempty"`
	// RowsAffected is SQL Server's row count, absent under SET NOCOUNT ON.
	RowsAffected *int64 `json:"rowsAffected,omitempty"`
}

// ExecResultSet keeps rows as arrays: a result set may repeat a column name.
type ExecResultSet struct {
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
}

func (o ExecOutput) Pretty() api.Text {
	out := clicky.Text("")
	for _, batch := range o.Batches {
		for _, set := range batch.ResultSets {
			out = out.Add(set.table()).NewLine().Append(fmt.Sprintf("(%d rows)", len(set.Rows))).NewLine()
		}
		if batch.RowsAffected != nil && len(batch.ResultSets) == 0 {
			out = out.Append(fmt.Sprintf("(%d rows affected)", *batch.RowsAffected)).NewLine()
		}
	}
	return out
}

func (s ExecResultSet) table() api.TextTable {
	table := api.TextTable{}
	for i, column := range s.Columns {
		table.Headers = append(table.Headers, clicky.Text(column))
		table.FieldNames = append(table.FieldNames, strconv.Itoa(i))
	}
	for _, values := range s.Rows {
		row := api.TableRow{}
		for i, value := range values {
			text := "NULL"
			if value != nil {
				text = fmt.Sprint(value)
			}
			row[strconv.Itoa(i)] = api.TypedValue{Textable: clicky.Text(text)}
		}
		table.Rows = append(table.Rows, row)
	}
	return table
}

func addExecCommand(root *cobra.Command, stdin io.Reader) {
	var target TargetOptions
	var input InputOptions
	cmd := &cobra.Command{
		Use:   "exec [SQL]",
		Short: "Run SQL as written against a database",
		Long:  execHelp,
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				input.SQL = args[0]
			}
			script, err := readSQL(input, stdin)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			output, runErr := runExec(ctx, target, script, cmd.ErrOrStderr())
			if len(output.Batches) == 0 {
				return runErr
			}
			text, err := clicky.Format(output, clicky.Flags.FormatOptions)
			if err == nil {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), strings.TrimRight(text, "\n"))
			}
			return errors.Join(runErr, err)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&target.DSN, "dsn", "", "Connection string or connection:// reference (required)")
	flags.StringVar(&target.Driver, "driver", "", "Driver override, matching the connection")
	flags.StringVar(&target.ConnectionsDir, "connections-dir", "", "Directory of named connections")
	flags.StringVarP(&input.File, "file", "f", "", "Read SQL from a file instead")
	// Arbitrary SQL over HTTP would give every UI client the connection's rights.
	clicky.MarkLocalOnly(cmd)
	root.AddCommand(cmd)
}

// runExec runs script's batches in order on one session, so SET options and
// temporary tables carry over, and stops at the first failure. It returns the
// batches that finished, with the failure. Messages go to notices as they arrive.
func runExec(ctx context.Context, target TargetOptions, script string, notices io.Writer) (_ ExecOutput, returnErr error) {
	conn, err := target.open(ctx, false)
	if err != nil {
		return ExecOutput{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, conn.DB.Close()) }()
	batches, err := execBatches(conn.Dialect, script)
	if err != nil {
		return ExecOutput{}, err
	}
	session, err := conn.DB.Conn(ctx)
	if err != nil {
		return ExecOutput{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, session.Close()) }()
	run := execBatch
	if conn.Dialect == "sqlserver" {
		run = func(ctx context.Context, session *sql.Conn, text string) (ExecBatch, error) {
			return execSQLServerBatch(ctx, session, text, notices)
		}
	}
	output := ExecOutput{}
	for i, text := range batches {
		batch, err := run(ctx, session, text)
		if err != nil {
			return output, fmt.Errorf("batch %d of %d: %w", i+1, len(batches), err)
		}
		batch.Index = i + 1
		output.Batches = append(output.Batches, batch)
	}
	return output, nil
}

func execBatches(dialect, script string) ([]string, error) {
	if dialect != "sqlserver" {
		return []string{script}, nil
	}
	return sqlglot.SplitSQLServerScript(script)
}

func execBatch(ctx context.Context, session *sql.Conn, text string) (_ ExecBatch, returnErr error) {
	rows, err := session.QueryContext(ctx, text)
	if err != nil {
		return ExecBatch{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	var batch ExecBatch
	for {
		if err := batch.read(rows); err != nil {
			return ExecBatch{}, err
		}
		if !rows.NextResultSet() {
			return batch, rows.Err()
		}
	}
}

// execSQLServerBatch reads a batch through the driver's message loop, which
// delivers result sets, row counts, messages and errors in order. T-SQL can
// continue past an error, so the loop drains the batch and reports every one.
func execSQLServerBatch(ctx context.Context, session *sql.Conn, text string, notices io.Writer) (_ ExecBatch, returnErr error) {
	messages := &sqlexp.ReturnMessage{}
	rows, err := session.QueryContext(ctx, text, messages)
	if err != nil {
		return ExecBatch{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, rows.Close()) }()
	var batch ExecBatch
	var failures []error
	for active := true; active; {
		switch message := messages.Message(ctx).(type) {
		case sqlexp.MsgNotice:
			batch.Messages = append(batch.Messages, message.Message.String())
			if _, err := fmt.Fprintln(notices, message.Message.String()); err != nil {
				failures = append(failures, err)
			}
		case sqlexp.MsgNext:
			if err := batch.read(rows); err != nil {
				failures = append(failures, err)
			}
		case sqlexp.MsgRowsAffected:
			if batch.RowsAffected == nil {
				batch.RowsAffected = new(int64)
			}
			*batch.RowsAffected += message.Count
		case sqlexp.MsgError:
			failures = append(failures, message.Error)
		case sqlexp.MsgNextResultSet:
			active = rows.NextResultSet()
		}
	}
	return batch, errors.Join(append(failures, rows.Err(), ctx.Err())...)
}

// read appends the current result set; a statement without columns adds none.
func (b *ExecBatch) read(rows *sql.Rows) error {
	types, err := rows.ColumnTypes()
	if err != nil {
		return fmt.Errorf("describe result set: %w", err)
	}
	set := ExecResultSet{Rows: [][]any{}}
	for _, column := range types {
		set.Columns = append(set.Columns, column.Name())
	}
	for rows.Next() {
		values, pointers := make([]any, len(types)), make([]any, len(types))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return fmt.Errorf("read row %d: %w", len(set.Rows)+1, err)
		}
		for i, column := range types {
			if values[i], err = execValue(column.DatabaseTypeName(), values[i]); err != nil {
				return fmt.Errorf("read column %q: %w", column.Name(), err)
			}
		}
		set.Rows = append(set.Rows, values)
	}
	if len(types) > 0 {
		b.ResultSets = append(b.ResultSets, set)
	}
	return rows.Err()
}

// execValue spells the bytes a driver returns for decimals, GUIDs and binary
// columns as the text a reader expects; every other value is kept.
func execValue(databaseType string, value any) (any, error) {
	data, ok := value.([]byte)
	if !ok {
		return value, nil
	}
	switch strings.ToUpper(databaseType) {
	case "UNIQUEIDENTIFIER":
		var id mssql.UniqueIdentifier
		if err := id.Scan(data); err != nil {
			return nil, err
		}
		return id.String(), nil
	case "BINARY", "VARBINARY", "IMAGE", "TIMESTAMP", "ROWVERSION", "BLOB", "BYTEA":
		return fmt.Sprintf("0x%X", data), nil
	}
	return string(data), nil
}
