package analysis_test

import (
	"github.com/flanksource/sqlglot-go/sqlglot/access"
	"github.com/flanksource/sqlglot-go/sqlglot/access/analysis"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"testing"
)

func TestAnalysis(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "Statement analysis") }

var _ = Describe("SELECT analysis", func() {
	It("keeps structured output on the statement of a T-SQL batch", func() {
		f, err := access.ReadTSQL("SELECT t.Amount FROM Orders t WHERE t.ID=@id")
		Expect(err).NotTo(HaveOccurred())
		Expect(f.Script.Body[0].Analysis.Result.Projections).To(Equal([]analysis.Projection{{Column: "Amount", Table: "Orders"}}))
	})
	It("retains the projected expression, predicate and limit separately", func() {
		s, err := analysis.Parse("SELECT TOP 1 t.Amount FROM Orders t WHERE t.ID = @id", "tsql", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(s.Result).To(Equal(&analysis.Result{Table: "Orders", Projections: []analysis.Projection{{Table: "Orders", Column: "Amount"}}, Predicates: []analysis.Predicate{{Column: "ID", Operator: "EQ", Parameters: 1}}, Limit: 1}))
	})
})
