package sqlserver

import (
	"context"
	"crypto/sha1" // #nosec G505 -- compatibility with historic checksums.
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
)

type HistoryImport struct {
	Table     string   `json:"table" yaml:"table"`
	Column    string   `json:"column" yaml:"column"`
	Algorithm string   `json:"algorithm" yaml:"algorithm"`
	Scripts   []string `json:"scripts" yaml:"-"`
}

func (h HistoryImport) Validate() error {
	if _, err := scripts.QuoteName(h.Table); err != nil {
		return err
	}
	if strings.TrimSpace(h.Column) == "" || strings.ContainsAny(h.Column, ".\x00\r\n") {
		return fmt.Errorf("invalid history column %q", h.Column)
	}
	if h.Algorithm != "sha1" && h.Algorithm != "sha256" {
		return fmt.Errorf("history algorithm must be sha1 or sha256")
	}
	return nil
}

func observeImportedHistory(ctx context.Context, q queryer, history HistoryImport, items []scripts.Script, states map[string]scripts.State) (cause error) {
	if err := history.Validate(); err != nil {
		return err
	}
	pending := map[string][]scripts.Script{}
	for _, script := range items {
		if slices.Contains(history.Scripts, script.ID) && states[script.ID].Hash == "" && !script.NoStatements {
			match := historyChecksum(history.Algorithm, script.SQL)
			pending[match] = append(pending[match], script)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	table, _ := scripts.QuoteName(history.Table)
	query := fmt.Sprintf("SELECT [%s] FROM %s", strings.ReplaceAll(history.Column, "]", "]]"), table)
	statement := `IF OBJECT_ID(@p1, N'U') IS NOT NULL
    EXEC(N'` + strings.ReplaceAll(query, "'", "''") + `');
ELSE
    SELECT CAST(NULL AS varchar(64)) WHERE 1 = 0;`
	rows, err := q.QueryContext(ctx, statement, history.Table)
	if err != nil {
		return fmt.Errorf("observe script history %s: %w", history.Table, err)
	}
	defer func() { cause = errors.Join(cause, rows.Close()) }()
	for rows.Next() {
		var digest string
		if err := rows.Scan(&digest); err != nil {
			return fmt.Errorf("read script history checksum: %w", err)
		}
		for _, script := range pending[strings.ToLower(strings.TrimSpace(digest))] {
			hash := scripts.SourceHash(script.SQL)
			states[script.ID] = scripts.State{Version: 1, Hash: hash, SourceHash: hash, Outcome: scripts.ImportedHistory}
		}
	}
	return rows.Err()
}

func historyChecksum(algorithm, content string) string {
	if algorithm == "sha1" {
		sum := sha1.Sum([]byte(content)) // #nosec G401 -- compare the historic checksum.
		return hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}
