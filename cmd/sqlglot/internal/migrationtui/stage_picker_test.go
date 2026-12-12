package migrationtui

import (
	"context"
	"errors"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
	scriptplan "github.com/flanksource/sqlglot-go/database/migrate/scripts/sqlserver"
	"github.com/flanksource/sqlglot-go/database/migrate/workflow"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("deployment stage selection", func() {
	It("plans and reviews selected stages in order and stops after a failed apply", func(ctx SpecContext) {
		m := &model{ctx: ctx, target: Target{Label: "dev"}, width: 85, height: 20, opts: Options{
			NoColor: true, Stages: []string{"setup", "tenant-schema", "finalize"},
		}}
		var planned, applied []string
		m.opts.Plan = func(_ context.Context, req PlanRequest) (Plan, error) {
			planned = append(planned, req.Stage)
			return Plan{
				Result: workflow.PlanResult{Applicable: true, Steps: []workflow.Step{{SQL: "SELECT 1"}}},
				Apply: func(context.Context, []string, func(string)) (any, error) {
					applied = append(applied, req.Stage)
					if req.Stage == "tenant-schema" {
						return nil, errors.New("the stage failed")
					}
					return "applied", nil
				},
			}, nil
		}
		work := func(cmd tea.Cmd) tea.Cmd {
			batch := cmd().(tea.BatchMsg)
			_, next := m.Update(batch[1]())
			return next
		}
		Expect(m.Init()).To(BeNil())
		Expect(m.View()).To(And(ContainSubstring("[x] setup"), ContainSubstring("[x] tenant-schema"), ContainSubstring("[x] finalize")))
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		Expect(work(cmd)).To(BeNil())
		Expect(planned).To(Equal([]string{"setup"}))
		for _, stage := range []string{"setup", "tenant-schema"} {
			m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
			_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
			next := work(cmd)
			if stage == "setup" {
				Expect(work(next)).To(BeNil())
			} else {
				Expect(next).To(BeNil())
				Expect(m.err).To(MatchError("the stage failed"))
			}
		}
		Expect(planned).To(Equal([]string{"setup", "tenant-schema"}))
		Expect(applied).To(Equal(planned))
	})

	It("advances through an empty stage but stops on a blocked script", func(ctx SpecContext) {
		m := &model{ctx: ctx, stageQueue: []string{"setup", "finalize"}}
		plan := &Plan{Result: workflow.PlanResult{Applicable: true, ScriptPlan: &scriptplan.PlanFile{
			Bundle:  scriptplan.PlanBundle{Stage: &scripts.Stage{Name: "setup"}},
			Actions: []scripts.Pending{{Blocked: []string{"blocked prerequisite"}}},
		}}}
		Expect(m.advanceStage(finished{next: review, plan: plan})).To(BeNil())
		Expect(m.currentStage()).To(Equal("setup"))
		plan.Result.ScriptPlan.Actions = nil
		Expect(m.advanceStage(finished{next: review, plan: plan})).NotTo(BeNil())
		Expect(m.currentStage()).To(Equal("finalize"))
	})
})
