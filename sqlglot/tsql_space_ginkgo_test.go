package sqlglot

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("T-SQL SPACE", func() {
	It("is read as a Space and written back", func() {
		tree, err := ParseOne("select concat(first_name, space(2), last_name) from customers where code = space(@width)", "tsql")
		Expect(err).NotTo(HaveOccurred())
		Expect(tree.FindAll("Space")).To(HaveLen(2))
		written, err := Generate(tree, "tsql")
		Expect(err).NotTo(HaveOccurred())
		Expect(written).To(Equal("SELECT CONCAT(first_name, SPACE(2), last_name) FROM customers WHERE code = SPACE(@width)"))
	})
})
