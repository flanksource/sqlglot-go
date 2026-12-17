package workflow

import (
	scriptplan "github.com/flanksource/sqlglot-go/database/migrate/scripts/sqlserver"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("an apply's outcome with its security step", func() {
	unit := func(outcome engine.Outcome, statements int) engine.UnitResult {
		return engine.UnitResult{ID: securityUnit, Outcome: outcome, Statements: statements}
	}

	DescribeTable("for a schema artifact",
		func(before engine.Outcome, security engine.UnitResult, outcome engine.Outcome, steps int) {
			result := ApplyResult{Hash: "abc", Outcome: before, Steps: 2, Units: []engine.UnitResult{{ID: "tables", Outcome: before, Statements: 2}}}
			result.addSecurity(security)
			Expect(result.Outcome).To(Equal(outcome))
			Expect(result.Steps).To(Equal(steps))
			Expect(result.Units).To(HaveLen(2))
			Expect(result.Units[1]).To(Equal(security))
		},
		Entry("only permissions changed", engine.AlreadyApplied, unit(engine.Applied, 3), engine.Applied, 5),
		Entry("only tables changed", engine.Applied, unit(engine.AlreadyApplied, 0), engine.Applied, 2),
		Entry("nothing changed", engine.AlreadyApplied, unit(engine.AlreadyApplied, 0), engine.AlreadyApplied, 2),
		Entry("the permissions failed after the tables", engine.Applied, unit(engine.Failed, 0), engine.Failed, 2),
		Entry("the permissions' commit is unknown", engine.AlreadyApplied, unit(engine.CommitUnknown, 3), engine.CommitUnknown, 5),
	)

	DescribeTable("for a script plan",
		func(before string, security engine.UnitResult, outcome string) {
			result := scriptplan.Result{Outcome: before}
			result.AddSecurity(security)
			Expect(result.Outcome).To(Equal(outcome))
			Expect(result.Security).To(HaveValue(Equal(security)))
		},
		Entry("only permissions changed", "already-applied", unit(engine.Applied, 3), "applied"),
		Entry("nothing changed", "already-applied", unit(engine.AlreadyApplied, 0), "already-applied"),
		Entry("scripts left warnings", "applied-with-warnings", unit(engine.Applied, 3), "applied-with-warnings"),
		Entry("the permissions failed after the scripts", "applied", unit(engine.Failed, 0), "partial"),
		Entry("the permissions failed and nothing else ran", "already-applied", unit(engine.Failed, 0), "failed"),
		Entry("the permissions' commit is unknown", "applied", unit(engine.CommitUnknown, 3), "commit-unknown"),
	)
})
