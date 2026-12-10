package security

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/sqlglot-go/migrate/engine"
)

// ArtifactVersion is the format of the artifacts Plan writes.
const ArtifactVersion = 1

// Statement is one reviewed security statement. Destructive marks a revoke
// or a dropped membership.
type Statement struct {
	SQL         string `json:"sql"`
	Destructive bool   `json:"destructive,omitempty"`
}

// Artifact is a reviewed security plan: the request it was planned from and
// the statements that bring the baseline to the spec.
type Artifact struct {
	Version int `json:"version"`
	PlanRequest
	Statements []Statement `json:"statements"`
	Hash       string      `json:"hash"`
}

// Plan derives the statements that bring req.Baseline to req.Spec.
func Plan(req PlanRequest) (Artifact, error) {
	d, err := Lookup(req.Dialect)
	if err != nil {
		return Artifact{}, err
	}
	actions, err := planActions(d, req)
	if err != nil {
		return Artifact{}, err
	}
	a := Artifact{Version: ArtifactVersion, PlanRequest: req, Statements: []Statement{}}
	for _, act := range actions {
		statement, err := d.render(req.Baseline, act)
		if err != nil {
			return Artifact{}, err
		}
		a.Statements = append(a.Statements, Statement{SQL: statement, Destructive: act.destructive()})
	}
	a.Hash, err = artifactHash(a)
	return a, err
}

// PlanLive reads the live state and plans toward spec.
func PlanLive(ctx context.Context, db *sql.DB, req PlanRequest) (Artifact, error) {
	baseline, err := Inspect(ctx, db, req.Dialect, req.Schema, req.Spec)
	if err != nil {
		return Artifact{}, err
	}
	req.Baseline = baseline
	return Plan(req)
}

// Validate checks the version and hash, then re-plans from the artifact's own
// request and requires the same hash, so an edited statement is refused.
func Validate(a Artifact) error {
	if a.Version != ArtifactVersion {
		return fmt.Errorf("security: unsupported artifact version %d, want %d (re-plan)", a.Version, ArtifactVersion)
	}
	hash, err := artifactHash(a)
	if err != nil {
		return err
	}
	if hash != a.Hash {
		return fmt.Errorf("security: artifact hash mismatch: recorded %s, content hashes to %s", a.Hash, hash)
	}
	expected, err := Plan(a.PlanRequest)
	if err != nil {
		return fmt.Errorf("security: re-plan artifact: %w", err)
	}
	if expected.Hash != a.Hash {
		return fmt.Errorf("security: artifact does not match its baseline and planner version: re-plan gives %s, recorded %s", expected.Hash, a.Hash)
	}
	return nil
}

// ApplyOptions bounds how long a statement waits for a lock.
type ApplyOptions struct {
	LockTimeout time.Duration
}

// Apply validates the artifact and runs its statements as one unit of the
// dialect's migration session: one transaction, under the migration lock. When
// the live security drifted from its baseline it does nothing if the database
// already matches the spec, and refuses the artifact otherwise.
func Apply(ctx context.Context, db *sql.DB, a Artifact, opts ApplyOptions) (returnErr error) {
	if err := Validate(a); err != nil {
		return err
	}
	if len(a.Statements) == 0 {
		return nil
	}
	backend, err := engine.Lookup(a.Dialect)
	if err != nil {
		return err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("security: connect: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, conn.Close()) }()
	session, err := backend.Open(ctx, conn, engine.SessionOptions{LockTimeout: opts.LockTimeout, Unit: "security", Transactional: true})
	if err != nil {
		return fmt.Errorf("security: open session: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, session.Finish(ctx, returnErr == nil)) }()
	fresh, err := inspect(ctx, session.Q, a.Dialect, a.Schema, a.Spec)
	if err != nil {
		return err
	}
	if drifted(a.Baseline, fresh) {
		current := a.PlanRequest
		current.Baseline = fresh
		replanned, err := Plan(current)
		if err != nil {
			return fmt.Errorf("security: roles or grants changed since the plan was made: %w", err)
		}
		if len(replanned.Statements) == 0 {
			// Already applied: a second Apply of the same plan changes nothing.
			return nil
		}
		return errors.New("security: roles or grants changed since the plan was made: re-plan")
	}
	for _, s := range a.Statements {
		if _, err := session.Q.ExecContext(ctx, s.SQL); err != nil {
			return fmt.Errorf("security: %s: %w", s.SQL, err)
		}
	}
	return nil
}

func artifactHash(a Artifact) (string, error) {
	a.Hash = ""
	body, err := json.Marshal(a)
	if err != nil {
		return "", fmt.Errorf("security: hash artifact: %w", err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}
