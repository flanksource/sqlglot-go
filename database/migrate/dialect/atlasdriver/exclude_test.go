package atlasdriver_test

import (
	"ariga.io/atlas/sql/schema"
	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// parentChildSchema is a two-table schema whose child carries a foreign key
// into parent, the shape an inspection takes once it has followed a declared
// table's references into a table it then excludes.
func parentChildSchema() *schema.Schema {
	parentID := schema.NewIntColumn("id", "integer")
	parent := schema.NewTable("parent").AddColumns(parentID)
	parentRef := schema.NewIntColumn("parent_id", "integer")
	child := schema.NewTable("child").AddColumns(schema.NewIntColumn("id", "integer"), parentRef)
	fk := schema.NewForeignKey("child_parent_fk").AddColumns(parentRef).SetRefTable(parent).AddRefColumns(parentID)
	child.AddForeignKeys(fk)
	s := schema.New("main").AddTables(parent, child)
	schema.NewRealm(s)
	return s
}

func foreignKeySymbols(s *schema.Schema, table string) (onTable, onColumn []string) {
	t, ok := s.Table(table)
	Expect(ok).To(BeTrue(), "table %q missing", table)
	onTable, onColumn = []string{}, []string{}
	for _, fk := range t.ForeignKeys {
		onTable = append(onTable, fk.Symbol)
	}
	for _, c := range t.Columns {
		for _, fk := range c.ForeignKeys {
			onColumn = append(onColumn, fk.Symbol)
		}
	}
	return onTable, onColumn
}

var _ = Describe("excluding a foreign key target", func() {
	It("drops the foreign keys into an excluded table from the table and its columns", func() {
		s := parentChildSchema()
		Expect(atlasdriver.Exclude(s, []string{"parent"})).To(Succeed())

		_, parentKept := s.Table("parent")
		Expect(parentKept).To(BeFalse())
		onTable, onColumn := foreignKeySymbols(s, "child")
		Expect([][]string{onTable, onColumn}).To(Equal([][]string{{}, {}}))
	})

	It("keeps the foreign keys into a table the patterns leave alone", func() {
		s := parentChildSchema()
		Expect(atlasdriver.Exclude(s, []string{"unrelated"})).To(Succeed())

		onTable, onColumn := foreignKeySymbols(s, "child")
		Expect([][]string{onTable, onColumn}).To(Equal([][]string{{"child_parent_fk"}, {"child_parent_fk"}}))
	})
})
