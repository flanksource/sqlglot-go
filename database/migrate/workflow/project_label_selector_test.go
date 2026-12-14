package workflow

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a label selector", func() {
	vendor := map[string][]string{"scope": {"vendor"}}
	tenant := map[string][]string{"scope": {"tenant"}}
	unlabelled := map[string][]string{}

	DescribeTable("matches labels as a project's select does",
		func(entries []string, want []bool) {
			selector, err := ParseLabelSelector(entries)
			Expect(err).NotTo(HaveOccurred())
			Expect([]bool{selector.Matches(vendor), selector.Matches(tenant), selector.Matches(unlabelled)}).To(Equal(want))
		},
		Entry("an include requires the label", []string{"scope=vendor"}, []bool{true, false, false}),
		Entry("an exclude keeps every other source", []string{"!scope=vendor"}, []bool{false, true, true}),
		Entry("an optional include keeps unlabelled sources", []string{"?scope=tenant"}, []bool{false, true, true}),
		Entry("patterns ignore case and may be prefixes", []string{"scope=VEN*"}, []bool{true, false, false}),
		Entry("no selectors keep everything", nil, []bool{true, true, true}),
	)

	It("refuses an entry that is not key=pattern", func() {
		_, err := ParseLabelSelector([]string{"vendor"})
		Expect(err).To(MatchError(ContainSubstring("expected key=pattern")))
	})
})
