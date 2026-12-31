package sqlglot

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("T-SQL comparison operators", func() {
	DescribeTable("reads an operator written as separate symbols",
		func(operator, class, canonical string) {
			tree, err := ParseOne("SELECT id FROM items WHERE qty "+operator+" 5 AND name = 'x'", "tsql")
			Expect(err).NotTo(HaveOccurred())
			Expect(tree.FindAll(class)).To(HaveLen(1))
			Expect(tree.FindAll("Not")).To(BeEmpty())
			Expect(Generate(tree, "tsql")).To(Equal("SELECT id FROM items WHERE qty " + canonical + " 5 AND name = 'x'"))
		},
		Entry("not greater than", "!>", "LTE", "<="),
		Entry("not less than", "!<", "GTE", ">="),
		Entry("spaced not greater than", "! >", "LTE", "<="),
		Entry("spaced not less than", "! <", "GTE", ">="),
		Entry("spaced greater or equal", "> =", "GTE", ">="),
		Entry("spaced less or equal", "< =", "LTE", "<="),
		Entry("spaced not equal", "< >", "NEQ", "<>"),
		Entry("spaced exclamation not equal", "! =", "NEQ", "<>"),
		Entry("split across lines", ">\n\t=", "GTE", ">="),
	)

	DescribeTable("reads the operator wherever a comparison stands",
		func(sql, written string) {
			tree, err := ParseOne(sql, "tsql")
			Expect(err).NotTo(HaveOccurred())
			Expect(Generate(tree, "tsql")).To(Equal(written))
			script, err := ParseScript(sql, "tsql")
			Expect(err).NotTo(HaveOccurred())
			Expect(script.Diagnostics).To(BeEmpty())
			Expect(Generate(script.Tree, "tsql")).To(Equal(written))
		},
		Entry("a join condition of a derived table",
			"SELECT d.id FROM items AS i LEFT JOIN (SELECT o.id FROM orders AS o JOIN lines AS l ON l.id = o.id AND l.due > = '2020-01-01') AS d ON i.id = d.id",
			"SELECT d.id FROM items AS i LEFT JOIN (SELECT o.id AS id FROM orders AS o JOIN lines AS l ON l.id = o.id AND l.due >= '2020-01-01') AS d ON i.id = d.id"),
		Entry("a quantified subquery",
			"SELECT id FROM items WHERE qty > = ALL (SELECT qty FROM orders) AND qty !> ANY (SELECT qty FROM lines)",
			"SELECT id FROM items WHERE qty >= ALL (SELECT qty FROM orders) AND qty <= ANY (SELECT qty FROM lines)"),
		Entry("a CASE condition",
			"SELECT CASE WHEN qty + 1 < = 2 THEN 'a' ELSE 'b' END AS band FROM items",
			"SELECT CASE WHEN qty + 1 <= 2 THEN 'a' ELSE 'b' END AS band FROM items"),
	)

	DescribeTable("still refuses malformed SQL",
		func(sql string) {
			_, err := ParseOne(sql, "tsql")
			Expect(err).To(HaveOccurred())
			script, err := ParseScript(sql, "tsql")
			Expect(err != nil || len(script.Diagnostics) > 0).To(BeTrue(), "script accepted %q", sql)
		},
		Entry("NOT is not an exclamation mark", "SELECT id FROM items WHERE qty NOT > 5"),
		Entry("a lone exclamation mark", "SELECT id FROM items WHERE qty ! 5"),
		Entry("reversed symbols", "SELECT id FROM items WHERE qty = > 5"),
		Entry("a third symbol", "SELECT id FROM items WHERE qty > = = 5"),
		Entry("not greater or equal", "SELECT id FROM items WHERE qty !>= 5"),
		Entry("no right operand", "SELECT id FROM items WHERE qty !>"),
		Entry("an empty item in an IN list", "SELECT id FROM items WHERE code NOT IN ('a',,'b')"),
		Entry("no operator between conditions", "SELECT id FROM items WHERE code IN ('a','b') name IN ('c')"),
		Entry("a misspelt FROM", "SELECT code,label FOxrom items WHERE code = 'a' AND label IN('b')"),
		Entry("a trailing comma after EXEC arguments", "EXEC add_item @id= 'a',@name= 'b',"),
	)

	It("keeps the split operators to T-SQL", func() {
		for _, sql := range []string{"SELECT id FROM items WHERE qty > = 5", "SELECT id FROM items WHERE qty !> 5"} {
			_, err := ParseOne(sql, "postgres")
			Expect(err).To(HaveOccurred())
		}
	})
})
