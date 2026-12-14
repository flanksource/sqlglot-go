package workflow

import (
	"github.com/flanksource/sqlglot-go/migrate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const excludeConfig = `version: 1
mappings:
  - {match: 'schema/*.hcl'}
exclude: ['dbo.mct_*', 'audit.*']
`

var _ = Describe("a project's excluded database objects", func() {
	It("excludes the objects its schema.name patterns match, ignoring case as SQL Server does", func() {
		config, err := ParseProjectConfig([]byte(excludeConfig))
		Expect(err).NotTo(HaveOccurred())
		names := []migrate.Name{
			{Schema: "dbo", Name: "mct_dt_abc"},
			{Schema: "DBO", Name: "MCT_smoke"},
			{Schema: "audit", Name: "AnyTable"},
			{Schema: "dbo", Name: "AsPlan"},
			{Schema: "dbo", Name: "mc_ActivityPurgeStage"},
			{Schema: "sales", Name: "mct_x"},
		}
		var excluded []bool
		for _, name := range names {
			excluded = append(excluded, config.Excludes(name))
		}
		Expect(excluded).To(Equal([]bool{true, true, true, false, false, false}))
	})

	It("refuses a pattern that does not name schema.object", func() {
		for _, pattern := range []string{"mct_*", "dbo.", ".mct", "dbo.a.b", "dbo.[x"} {
			_, err := ParseProjectConfig([]byte("version: 1\nmappings:\n  - {match: 'a.sql'}\nexclude: ['" + pattern + "']\n"))
			Expect(err).To(MatchError(ContainSubstring("exclude")), pattern)
		}
	})
})
