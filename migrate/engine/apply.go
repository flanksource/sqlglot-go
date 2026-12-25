package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/flanksource/sqlglot-go/internal/migrationprogress"
)

type Outcome string

const (
	Applied        Outcome = "applied"
	AlreadyApplied Outcome = "already-applied"
	Failed         Outcome = "failed"
	CommitUnknown  Outcome = "commit-unknown"
)

type UnitResult struct {
	ID         string  `json:"id"`
	Outcome    Outcome `json:"outcome"`
	Statements int     `json:"statements"`
}

type Result struct {
	Hash    string       `json:"hash"`
	Outcome Outcome      `json:"outcome"`
	Units   []UnitResult `json:"units,omitempty"`
}

type ApplyRequest struct {
	Artifact         Artifact
	Hash             string
	Acknowledgements []string
	LockTimeout      time.Duration
	// OnUnit reports a unit before execution, using a one-based position.
	OnUnit func(position, total int, unit Unit) `json:"-"`
}

// PreconditionError reports a precondition query that returned a row.
type PreconditionError struct {
	Unit    string
	ID      string
	Change  string
	Message string
}

func (e *PreconditionError) Error() string {
	return fmt.Sprintf("%s: precondition failed: %s", e.Change, e.Message)
}

var errPostcondition = errors.New("database does not match the desired state of the unit")

// ValidateRequest checks the reviewed inputs without touching a database.
func ValidateRequest(req ApplyRequest) error {
	if err := Validate(req.Artifact); err != nil {
		return err
	}
	if req.Hash != req.Artifact.Hash {
		return fmt.Errorf("engine: reviewed hash %q does not match migration artifact %s", req.Hash, req.Artifact.Hash)
	}
	if req.LockTimeout < 0 || req.LockTimeout > math.MaxInt32*time.Millisecond {
		return fmt.Errorf("engine: migration lock timeout must be between zero and %s, got %s", math.MaxInt32*time.Millisecond, req.LockTimeout)
	}
	return ValidateAcknowledgements(req.Artifact, req.Acknowledgements)
}

// Apply runs the artifact's units in order, each in its own transaction (or on
// a dedicated connection when it holds a non-transactional statement). A unit
// already at its desired state is skipped. The first error stops the run;
// earlier units stay committed and are reported, so a re-run resumes.
func Apply(ctx context.Context, db *sql.DB, req ApplyRequest) (_ Result, returnErr error) {
	result := Result{Hash: req.Hash, Outcome: Failed}
	if ctx == nil || db == nil {
		return result, errors.New("engine: artifact execution requires a context and database")
	}
	if err := ValidateRequest(req); err != nil {
		return result, err
	}
	ctx, finish := migrationprogress.Start(ctx, "Apply schema units")
	defer func() { finish(returnErr) }()
	d, err := Lookup(req.Artifact.Dialect)
	if err != nil {
		return result, err
	}
	progress := trackSchemaApply(ctx, req.Artifact)
	defer progress.cancelPending()
	migrationprogress.Update(ctx, "Checking target capabilities", 0, len(req.Artifact.Units))
	if err := checkCapabilities(ctx, d, db, req.Artifact); err != nil {
		return result, err
	}
	// Adoption and relinquishing a shared or already absent object can be
	// the entire apply. Use the same locked session even without DDL.
	if len(req.Artifact.Units) == 0 && req.Artifact.Desired.Ownership != nil {
		u := Unit{ID: "ownership", Transactional: true, Objects: schemaObjects(req.Artifact.Desired)}
		ur, err := applyUnit(ctx, db, d, req, u, progress)
		result.Outcome = ur.Outcome
		return result, err
	}
	ran := false
	for i, u := range req.Artifact.Units {
		subject := unitObjectNames(u.Objects)
		label := "Applying schema for " + subject
		migrationprogress.Update(ctx, label, i, len(req.Artifact.Units))
		if req.OnUnit != nil {
			req.OnUnit(i+1, len(req.Artifact.Units), u)
		}
		ur, err := applyUnit(ctx, db, d, req, u, progress)
		progress.finishUnit(u, ur, err)
		result.Units = append(result.Units, ur)
		if err != nil {
			result.Outcome = ur.Outcome
			return result, err
		}
		ran = ran || ur.Outcome == Applied
		migrationprogress.Update(ctx, "Completed schema for "+subject, i+1, len(req.Artifact.Units))
	}
	result.Outcome = AlreadyApplied
	if ran {
		result.Outcome = Applied
	}
	return result, nil
}

// checkCapabilities refuses an artifact planned against a database that has
// since changed what it can do. An empty fingerprint marks an artifact planned
// offline from two snapshots, which never saw a database, so there is nothing to compare.
func checkCapabilities(ctx context.Context, d Dialect, db *sql.DB, a Artifact) error {
	if a.Capabilities.Fingerprint == "" {
		return nil
	}
	now, err := d.Capabilities(ctx, db)
	if err != nil {
		return fmt.Errorf("engine: read %s capabilities: %w", a.Dialect, err)
	}
	if now.Fingerprint != a.Capabilities.Fingerprint {
		return fmt.Errorf("engine: planned against %q, database now reports %q: re-plan", a.Capabilities.Fingerprint, now.Fingerprint)
	}
	return nil
}

// applyUnit runs one unit on a dedicated connection through the dialect's
// session. Finish is called exactly once: commit=true only after the
// postcondition passed, false on every other path.
func applyUnit(ctx context.Context, db *sql.DB, d Dialect, req ApplyRequest, u Unit, progress schemaApplyProgress) (res UnitResult, err error) {
	res = UnitResult{ID: u.ID, Outcome: Failed}
	subject := unitObjectNames(u.Objects)
	conn, err := db.Conn(ctx)
	if err != nil {
		return res, fmt.Errorf("open migration connection for %s: %w", subject, err)
	}
	defer func() {
		if cerr := conn.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("close migration connection for %s: %w", subject, cerr))
			if res.Outcome == AlreadyApplied {
				res.Outcome = Failed
			}
		}
	}()
	ownership := req.Artifact.Desired.Ownership
	s, err := d.Open(ctx, conn, SessionOptions{LockTimeout: req.LockTimeout, Unit: u.ID, Transactional: u.Transactional, Ownership: ownership})
	if err != nil {
		return res, fmt.Errorf("open migration session for %s: %w", subject, err)
	}
	var commit bool
	if len(u.Changes) == 0 {
		res.Outcome = AlreadyApplied
	} else {
		commit, err = runUnit(ctx, d, s, req.Artifact, u, &res, progress)
	}
	if err == nil && ownership != nil && ownership.Changed() && !s.OwnershipApplied {
		commit = true
	}
	if ferr := s.Finish(ctx, commit); ferr != nil {
		if commit {
			res.Outcome = CommitUnknown
			return res, fmt.Errorf("commit outcome for %s is unknown: %w", subject, ferr)
		}
		if res.Outcome == AlreadyApplied {
			res.Outcome = Failed
		}
		return res, errors.Join(err, fmt.Errorf("finish migration session for %s: %w", subject, ferr))
	}
	if commit {
		res.Outcome = Applied
	}
	return res, err
}

// runUnit classifies the unit, runs its preconditions and statements, and
// checks the postcondition. It reports whether the work may be committed.
func runUnit(ctx context.Context, d Dialect, session UnitSession, a Artifact, u Unit, res *UnitResult, progress schemaApplyProgress) (commit bool, err error) {
	q := session.Q
	state, err := classifyUnit(ctx, d, q, a, u)
	if err != nil {
		return false, err
	}
	if state == UnitApplied {
		res.Outcome = AlreadyApplied
		return false, nil
	}
	if session.OwnershipApplied {
		return false, fmt.Errorf("definition ownership changed since preview for %s; plan again", unitObjectNames(u.Objects))
	}
	if err = runPreconditions(ctx, q, u, progress); err != nil {
		return false, err
	}
	if res.Statements, err = runStatements(ctx, d, q, u, progress); err != nil {
		return false, err
	}
	if state, err = classifyUnit(ctx, d, q, a, u); err != nil || state != UnitApplied {
		return false, fmt.Errorf("postcondition failed for %s: %w", unitObjectNames(u.Objects), errors.Join(errPostcondition, err))
	}
	return true, nil
}

func runPreconditions(ctx context.Context, q Querier, u Unit, progress schemaApplyProgress) error {
	for _, p := range u.Preconditions {
		change := progress.tasks[p.Change]
		ctx, err := progress.start(ctx, p.Change)
		if err != nil {
			return fmt.Errorf("start precondition for %s: %w", change.name, err)
		}
		migrationprogress.Update(ctx, "Checking preconditions", 0, change.total)
		failed, err := returnsRows(ctx, q, p.SQL)
		if err != nil {
			return fmt.Errorf("%s: run precondition: %w", change.name, err)
		}
		if failed {
			return &PreconditionError{Unit: u.ID, ID: p.ID, Change: change.name, Message: p.Message}
		}
	}
	return nil
}

func returnsRows(ctx context.Context, q Querier, query string) (bool, error) {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return false, err
	}
	found := rows.Next()
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	return found, nil
}

func runStatements(ctx context.Context, d Dialect, q Querier, u Unit, progress schemaApplyProgress) (int, error) {
	count := 0
	for _, op := range u.Ops {
		change := progress.tasks[op.Change]
		ctx, err := progress.start(ctx, op.Change)
		if err != nil {
			return count, fmt.Errorf("start %s: %w", change.name, err)
		}
		if len(op.Statements) == 0 {
			migrationprogress.Update(ctx, "Included in unit", change.completed, change.total)
			continue
		}
		migrationprogress.Update(ctx, "Executing SQL", change.completed, change.total)
		for _, s := range op.Statements {
			if err := d.Exec(ctx, q, s); err != nil {
				if s.Source != "" {
					err = fmt.Errorf("%s: %w", s.Source, err)
				}
				return count, fmt.Errorf("%s: %s phase, statement %d/%d: %w", change.name, op.Phase, change.completed+1, change.total, err)
			}
			count++
			change.completed++
			migrationprogress.Update(ctx, "Executing SQL", change.completed, change.total)
		}
		if change.completed == change.total {
			change.describe("Waiting for unit verification")
		}
	}
	return count, nil
}
