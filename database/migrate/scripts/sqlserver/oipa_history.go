package sqlserver

import (
	"context"
	"crypto/sha1" // #nosec G505 -- compatibility with existing OIPA checksums.
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
)

func observeOIPAHistory(ctx context.Context, q queryer, items []scripts.Script, states map[string]scripts.State) (cause error) {
	pending := map[string][]scripts.Script{}
	for _, script := range items {
		if script.Phase == scripts.Post && states[script.ID].Hash == "" && !script.NoStatements {
			sum := sha1.Sum([]byte(script.SQL)) // #nosec G401 -- match the legacy file's exact bytes.
			match := hex.EncodeToString(sum[:])
			pending[match] = append(pending[match], script)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	rows, err := q.QueryContext(ctx, `IF OBJECT_ID(N'dbo.RsPostDeploymentHistory', N'U') IS NOT NULL
    EXEC(N'SELECT FileChecksum FROM dbo.RsPostDeploymentHistory');
ELSE
    SELECT CAST(NULL AS varchar(40)) WHERE 1 = 0;`)
	if err != nil {
		return fmt.Errorf("observe OIPA post-deployment history: %w", err)
	}
	defer func() { cause = errors.Join(cause, rows.Close()) }()
	for rows.Next() {
		var digest string
		if err := rows.Scan(&digest); err != nil {
			return fmt.Errorf("read OIPA post-deployment checksum: %w", err)
		}
		for _, script := range pending[strings.ToLower(strings.TrimSpace(digest))] {
			hash := scripts.SourceHash(script.SQL)
			states[script.ID] = scripts.State{Version: 1, Hash: hash, SourceHash: hash, Outcome: scripts.LegacyPostDeployment}
		}
	}
	return rows.Err()
}
