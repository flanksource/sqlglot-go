package workflow

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/flanksource/sqlglot-go/database/migrate/security"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

// securityUnit names the steps of a plan's security statements.
const securityUnit = security.Unit

// validateSecurity checks the plan file's security artifact, if it has one,
// against its own hash and the target.
func validateSecurity(pf planFile, dialect, schema string) error {
	a := pf.envelope.Security
	if a == nil {
		return nil
	}
	switch {
	case dialect != "" && a.Dialect != dialect:
		return fmt.Errorf("the security plan is for %s, not the target's %s", a.Dialect, dialect)
	case schema != "" && a.Schema != schema:
		return fmt.Errorf("the security plan covers schema %q, not the target's %q", a.Schema, schema)
	}
	return security.Validate(*a)
}

// addSecurity appends the security statements as the plan's last steps and
// keeps the whole plan file as the artifact, so the security plan travels
// with it to apply.
func (result *PlanResult) addSecurity(pf planFile, dialect, schema string) error {
	a := pf.envelope.Security
	if a == nil {
		return nil
	}
	if err := validateSecurity(pf, dialect, schema); err != nil {
		return err
	}
	result.Security, result.Artifact = a, pf.original
	if len(a.Statements) == 0 {
		return result.complete()
	}
	unit := Unit{ID: securityUnit, Changes: []string{}, Objects: []migrate.Name{}, Transactional: true, Steps: []string{}}
	for i, s := range a.Statements {
		id := fmt.Sprintf("%s/%d", securityUnit, i+1)
		result.Steps = append(result.Steps, Step{ID: id, SQL: s.SQL, Destructive: s.Destructive, Unit: securityUnit, Phase: securityUnit})
		unit.Steps = append(unit.Steps, id)
	}
	result.Units = append(result.Units, unit)
	return result.complete()
}

// addSecurity counts the security step into the result of the schema before it.
func (r *ApplyResult) addSecurity(unit engine.UnitResult) {
	r.Units = append(r.Units, unit)
	r.Steps += unit.Statements
	if unit.Outcome != engine.AlreadyApplied {
		r.Outcome = unit.Outcome
	}
}

// applySecurity applies the plan file's security artifact, if it has one,
// after its schema artifact or script plan, and hands add what it did.
func applySecurity(ctx context.Context, db *sql.DB, pf planFile, opts ApplyOptions, add func(engine.UnitResult)) error {
	if pf.envelope.Security == nil || len(pf.envelope.Security.Statements) == 0 {
		return nil
	}
	result, err := security.Apply(ctx, db, *pf.envelope.Security, security.ApplyOptions{
		LockTimeout: opts.LockTimeout, PasswordDir: opts.PasswordDir, PasswordGenerated: opts.PasswordGenerated,
	})
	add(result)
	if err != nil {
		return fmt.Errorf("apply roles and permissions: %w", err)
	}
	return nil
}
