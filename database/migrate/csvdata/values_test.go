package csvdata

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CSV decimal binding", func() {
	DescribeTable("preserves exact decimal values before staging", func(kind, input, expected string) {
		value, err := (column{Type: kind}).bind(input)
		Expect(err).NotTo(HaveOccurred())
		Expect(value).To(Equal(expected))
	},
		Entry("CSV rate in scientific notation", "decimal", "1.2345678901234567890123456789E-8", "0.000000012345678901234567890123456789"),
		Entry("numeric with a positive exponent", "numeric", "-1.25e+3", "-1250"),
		Entry("plain decimal", "decimal", "10.500", "10.500"),
		Entry("ordinary invalid text reaches SQL Server conversion", "decimal", "example", "example"),
		Entry("float", "float", "1e-100", "1e-100"),
		Entry("text", "nvarchar", "1e-100", "1e-100"),
	)

	DescribeTable("rejects malformed or oversized decimal expansions", func(input, problem string) {
		_, err := (column{Type: "decimal"}).bind(input)
		Expect(err).To(MatchError(ContainSubstring(problem)))
	},
		Entry("invalid exponent", "1.2e+", "invalid decimal in scientific notation"),
		Entry("excessive exponent", "1e-2147483648", "decimal exponent is too large to expand"),
	)
})
