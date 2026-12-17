package security

import (
	"cmp"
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

// Unit names the one transaction the security statements run in.
const Unit = "security"

// ArtifactVersion is the format of the artifacts Plan writes.
const ArtifactVersion = 1

// Statement is one reviewed security statement. Destructive marks a revoke
// or a dropped membership.
type Statement struct {
	SQL         string `json:"sql"`
	Destructive bool   `json:"destructive,omitempty"`
	// GeneratePassword is the login whose password Apply generates and puts in
	// place of the placeholder in SQL.
	GeneratePassword string `json:"generatePassword,omitempty"`
}

// Artifact is a reviewed security plan: the request it was planned from and
// the statements that bring the baseline to the spec.
type Artifact struct {
	Version int `json:"version"`
	PlanRequest
	Statements []Statement `json:"statements"`
	// Warnings are what the plan leaves out or could not check.
	Warnings []string `json:"warnings,omitempty"`
	Hash     string   `json:"hash"`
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
		planned := Statement{SQL: statement, Destructive: act.destructive()}
		if act.Kind == createLogin && act.PasswordHash == "" {
			planned.GeneratePassword = act.Role
		}
		a.Statements = append(a.Statements, planned)
	}
	if req.Server != nil {
		a.Warnings = req.Server.warnings()
	}
	a.Hash, err = artifactHash(a)
	return a, err
}

// PlanLive reads the live state and plans toward spec.
func PlanLive(ctx context.Context, db *sql.DB, req PlanRequest) (Artifact, error) {
	req, err := inspectAll(ctx, db, req)
	if err != nil {
		return Artifact{}, err
	}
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

type ApplyOptions struct {
	// LockTimeout bounds how long a statement waits for a lock.
	LockTimeout time.Duration
	// PasswordDir receives the generated passwords; empty is DefaultPasswordDir.
	PasswordDir string
	// PasswordGenerated is told where each password of a login Apply created is.
	PasswordGenerated func(PasswordFile)
}

// Apply validates the artifact and runs its statements as one unit of the
// dialect's migration session: one transaction, under the migration lock. When
// the live security drifted from its baseline it does nothing if the database
// already matches the spec, and refuses the artifact otherwise. A generated
// password is on disk before its login is created, and removed if the
// statements fail; when only the commit fails it is kept, because the server
// may have committed.
func Apply(ctx context.Context, db *sql.DB, a Artifact, opts ApplyOptions) (result engine.UnitResult, returnErr error) {
	result = engine.UnitResult{ID: Unit, Outcome: engine.Failed}
	if err := Validate(a); err != nil {
		return result, err
	}
	if len(a.Statements) == 0 {
		result.Outcome = engine.AlreadyApplied
		return result, nil
	}
	backend, err := engine.Lookup(a.Dialect)
	if err != nil {
		return result, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return result, fmt.Errorf("security: connect: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, conn.Close()) }()
	var passwords []PasswordFile
	ran := false
	defer func() {
		switch {
		case returnErr != nil && !ran:
			returnErr = errors.Join(returnErr, removePasswords(passwords))
			return
		case returnErr != nil && len(passwords) > 0:
			returnErr = fmt.Errorf("%w (the login may exist all the same: generated passwords are in %v)", returnErr, passwords)
			return
		}
		for _, file := range passwords {
			if opts.PasswordGenerated != nil {
				opts.PasswordGenerated(file)
			}
		}
	}()
	session, err := backend.Open(ctx, conn, engine.SessionOptions{LockTimeout: opts.LockTimeout, Unit: Unit, Transactional: true})
	if err != nil {
		return result, fmt.Errorf("security: open session: %w", err)
	}
	defer func() {
		if err := session.Finish(ctx, returnErr == nil); err != nil {
			result.Outcome = engine.Failed
			if ran {
				result.Outcome = engine.CommitUnknown
			}
			returnErr = errors.Join(returnErr, err)
		}
	}()
	fresh, err := inspectAll(ctx, session.Q, a.PlanRequest)
	if err != nil {
		return result, err
	}
	if requestDrifted(a.PlanRequest, fresh) {
		replanned, err := Plan(fresh)
		if err != nil {
			return result, fmt.Errorf("security: roles or grants changed since the plan was made: %w", err)
		}
		if len(replanned.Statements) == 0 {
			// A second Apply of the same plan changes nothing.
			result.Outcome = engine.AlreadyApplied
			return result, nil
		}
		return result, errDrift
	}
	for _, s := range a.Statements {
		statement := s.SQL
		if s.GeneratePassword != "" {
			password, file, err := generatePassword(cmp.Or(opts.PasswordDir, DefaultPasswordDir()), s.GeneratePassword)
			if err != nil {
				return result, err
			}
			passwords = append(passwords, file)
			statement = s.withPassword(password)
		}
		if _, err := session.Q.ExecContext(ctx, statement); err != nil {
			return result, fmt.Errorf("security: %s: %w", s.SQL, err)
		}
	}
	ran = true
	result.Outcome, result.Statements = engine.Applied, len(a.Statements)
	return result, nil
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
