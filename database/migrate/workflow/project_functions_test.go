package workflow

import (
	scriptplan "github.com/flanksource/sqlglot-go/database/migrate/scripts/sqlserver"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const functionsConfig = `version: 1
mappings:
  - {match: 'scripts/*.sql'}
functions:
  - {name: dbo.get_country, type: varchar}
  - {name: dbo.get_env, type: varchar, nullable: true, prerequisites: [asenv]}
`

var _ = Describe("a project's tracked functions", func() {
	It("registers each declared function as the script planner does", func() {
		config, err := ParseProjectConfig([]byte(functionsConfig))
		Expect(err).NotTo(HaveOccurred())

		Expect(projectFunctions(config.Functions)).To(Equal([]scriptplan.Function{
			{Name: "dbo.get_country", Type: "varchar"},
			{Name: "dbo.get_env", Type: "varchar", Nullable: true, Prerequisites: []string{"asenv"}},
		}))
	})

	DescribeTable("refuses an invalid declaration, naming the function", func(functions, message string) {
		_, err := ParseProjectConfig([]byte("version: 1\nmappings:\n  - {match: 'a.sql'}\nfunctions:\n" + functions))
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("no type", "  - {name: dbo.get_env}\n", `function "dbo.get_env" requires a name and a type`),
		Entry("no name", "  - {type: varchar}\n", `function "" requires a name and a type`),
		Entry("declared twice, whatever its case", "  - {name: dbo.get_env, type: varchar}\n  - {name: DBO.GET_ENV, type: varchar}\n", `function "DBO.GET_ENV" is declared twice`),
	)
})
