package scripts_test

import (
	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeTable("uncertain migration outcomes", func(outcome string) {
	const id = "seed"
	opts := scripts.PlanOptions{Target: "example", Scripts: []scripts.Script{{ID: id, Path: "seed.sql", Phase: scripts.Post, SQL: "SELECT 1"}}}
	opts.Recorded = recorded(Must(scripts.Build(opts)))
	state := opts.Recorded[id]
	state.Outcome = outcome
	opts.Recorded[id] = state
	blocked := Must(scripts.Build(opts))
	Expect(selected(blocked)).To(BeEmpty())
	Expect(blocked.Scripts[0].Blocked).To(Equal([]string{"reconciliation required: " + outcome}))
	opts.RetryUncertain = true
	retry := Must(scripts.Build(opts))
	Expect(selected(retry)).To(Equal([]string{id}))
	Expect(retry.Scripts[0].Reasons).To(Equal([]string{"retry-failed"}))
	Expect(retry.Warnings).To(ContainElement(And(ContainSubstring("seed.sql"), ContainSubstring(outcome))))
	state.Outcome = "applied"
	opts.Recorded[id] = state
	clean := Must(scripts.Build(opts))
	Expect(selected(clean)).To(BeEmpty())
	Expect(clean.Warnings).To(BeEmpty())
}, Entry("partial", "partial"), Entry("unknown commit", "commit-unknown"))
