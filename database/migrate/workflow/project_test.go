package workflow

import (
	"fmt"
	"os"
	"path/filepath"
	"testing/fstest"

	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = It("reads arbitrary deployment stage names from project YAML", func() {
	cfg, err := ParseProjectConfig([]byte(`version: 1
mappings:
  - match: 'scripts/*.sql'
stages:
  prepare-release:
    select: ['stage=prepare']
    schema: true
  finish-release:
    select: ['stage=finish']
`))
	Expect(err).NotTo(HaveOccurred())
	Expect(cfg.Stages).To(HaveKey("prepare-release"))
	Expect(cfg.Stages).To(HaveKey("finish-release"))
})

var _ = It("orders eligible stages and excludes the vendor stage under the default source selection", func() {
	files := fstest.MapFS{
		ProjectConfigName: {Data: []byte(`version: 1
select: ['!scope=vendor']
mappings:
  - match: setup.sql
    labels: {stage: [setup]}
  - match: finalize.sql
    labels: {stage: [finalize]}
  - match: tenant.hcl
    labels: {scope: [tenant]}
  - match: vendor.hcl
    labels: {scope: [vendor]}
stages:
  finalize: {order: 30, select: [stage=finalize]}
  tenant: {order: 20, select: [scope=tenant], schema: true}
  vendor: {order: 40, select: [scope=vendor], schema: true}
  setup: {order: 10, select: [stage=setup]}
`)},
		"setup.sql":    {Data: []byte("SELECT 1")},
		"finalize.sql": {Data: []byte("SELECT 2")},
		"tenant.hcl":   {Data: []byte("schema \"dbo\" {}")},
		"vendor.hcl":   {Data: []byte("schema \"dbo\" {}")},
	}
	project, err := LoadProject(files)
	Expect(err).NotTo(HaveOccurred())
	stages, err := project.DeploymentStages(nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(stages).To(Equal([]string{"setup", "tenant", "finalize"}))
	stages, err = project.DeploymentStages([]string{"stage=finalize"})
	Expect(err).NotTo(HaveOccurred())
	Expect(stages).To(Equal([]string{"finalize"}))
})

var _ = DescribeTable("rejects a CSV root outside the project",
	func(root string) {
		_, err := ParseProjectConfig(fmt.Appendf(nil, "version: 1\ncsvRoot: %q\n", root))
		Expect(err).To(MatchError(ContainSubstring("csvRoot must be a project-relative directory")))
	},
	Entry("absolute", "/data"),
	Entry("parent traversal", "../data"),
	Entry("Windows drive", `C:\data`),
)

var _ = It("loads the deployment example's metadata as parameterized project SQL", func() {
	project, err := LoadProject(os.DirFS("../../../examples/oipa-deployment"))
	Expect(err).NotTo(HaveOccurred())
	Expect(project.config.Groups["before-rules"]).To(Equal([]string{"prepare-release", "deployment-metadata"}))
	resolved, stage, err := project.stage("deployment-metadata", map[string]string{
		"country":     "MW",
		"environment": "Example's test",
		"revision":    "0123456789abcdef0123456789abcdef01234567",
	}, false)
	Expect(err).NotTo(HaveOccurred())
	Expect(stage.Scripts).To(Equal([]string{"deployment/environment.sql"}))
	Expect(stage.Ledger).To(Equal(project.config.Ledger))
	Expect(resolved.Files()).To(HaveLen(1))
	Expect(resolved.Files()[0].Content).To(ContainSubstring("N'Example''s test'"))
})

var _ = It("reports required SQL bodies outside the project mapping before planning", func() {
	project, err := LoadProject(fstest.MapFS{
		ProjectConfigName: {Data: []byte(`version: 1
mappings:
  - match: 'scripts/{PreDeployment_*,PostDeployment_*}/data.xml'
    transform: '{"sql": read("SQLData.xml")}'
requireMapped: ['scripts/*/SQLData.xml']
ignore:
  - 'scripts/PostDeployment_ignored/data.xml'
  - 'scripts/PostDeployment_ignored/SQLData.xml'
`)},
		"scripts/PreDeployment_mapped/data.xml":       {Data: []byte("<root/>")},
		"scripts/PreDeployment_mapped/SQLData.xml":    {Data: []byte("SELECT 1;")},
		"scripts/PostDeployment_ignored/SQLData.xml":  {Data: []byte("SELECT 2;")},
		"scripts/PostDeployment_unmapped/SQLData.xml": {Data: []byte("SELECT 3;")},
	})
	Expect(err).NotTo(HaveOccurred())
	Expect(project.unmapped).To(Equal([]string{"scripts/PostDeployment_unmapped/SQLData.xml"}))
})

var _ = Describe("migration project source mapping", func() {
	It("infers direct and transformed kinds, merges labels and ignores matching sources", func() {
		project, err := LoadProject(fstest.MapFS{
			ProjectConfigName: {Data: []byte(`version: 1
mappings:
  - match: 'schema/**/*.hcl'
    labels: {component: [billing]}
  - match: 'legacy/baseline.txt'
    labels: {component: [inventory], country: [BW]}
    transform: '{"hcl": file.content, "id": "schema/baseline.hcl", "labels": {"country": ["ZW"]}}'
  - match: 'migrations/**/*.sql'
ignore: ['migrations/archive/**']
`)},
			"schema/tables.hcl":          {Data: []byte(`schema "public" {}`)},
			"legacy/baseline.txt":        {Data: []byte(`schema "public" {}`)},
			"migrations/seed.sql":        {Data: []byte(`SELECT 1`)},
			"migrations/archive/old.sql": {Data: []byte(`SELECT 2`)},
		})
		Expect(err).NotTo(HaveOccurred())
		var sources []ProjectSource
		for _, file := range project.Files() {
			sources = append(sources, file.ProjectSource)
		}
		Expect(sources).To(Equal([]ProjectSource{
			{Path: "legacy/baseline.txt", Kind: HCLContent, ID: "schema/baseline.hcl", Labels: map[string][]string{"component": {"inventory"}, "country": {"ZW"}}},
			{Path: "migrations/seed.sql", Kind: SQLContent, ID: "migrations/seed.sql"},
			{Path: "schema/tables.hcl", Kind: HCLContent, ID: "schema/tables.hcl", Labels: map[string][]string{"component": {"billing"}}},
		}))
	})

	It("maps OIPA identities, phases and countries while preserving SQL bytes", func() {
		config, err := os.ReadFile("testdata/oipa/.sqlglot-go.yaml")
		Expect(err).NotTo(HaveOccurred())
		const body = "SELECT N'café';\r\nGO\r\n"
		const guid = "2C6FB790-39C6-4DFF-853D-427F5B53FB23"
		for _, example := range []struct {
			folder, phase string
			labels        map[string][]string
		}{
			{"PreDeployment_Install_MW", "pre", nil},
			{"PostDeployment_Seed", "post", nil},
			{"PostDeployment_Renamed_BW_SZ", "post", map[string][]string{"country": {"BW", "SZ"}}},
			{"PostDeployment_ZW_Seed", "post", nil},
		} {
			dir := "scripts/" + example.folder
			project, err := LoadProject(fstest.MapFS{
				ProjectConfigName: {Data: config},
				dir + "/data.xml": {Data: []byte(fmt.Sprintf(`<root>
 <entry name="SQLSCRIPTGUID"> %s </entry>
 <entry name="SCRIPTNAME">Readable Script</entry>
 <entry name="SQLDATA" file="SQLData.xml"/>
</root>`, guid))},
				dir + "/SQLData.xml": {Data: []byte(body)},
				"tests/AsEnv.sql":    {Data: []byte("SELECT 2")},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(project.Files()).To(Equal([]ProjectFile{{
				ProjectSource: ProjectSource{Path: dir + "/data.xml", Kind: SQLContent, ID: "2c6fb790-39c6-4dff-853d-427f5b53fb23",
					Name: "Readable Script", Phase: example.phase, Labels: example.labels},
				BundlePath: dir + "/data.sql", Content: body,
				SQLRef: &scripts.SQLRef{Path: dir + "/SQLData.xml", SHA256: scripts.SourceHash(body)},
				Inputs: []string{dir + "/data.xml", dir + "/SQLData.xml"},
			}}))
		}
	})

	It("ignores a transform's ignored body and permits an explicit kind override", func() {
		project, err := LoadProject(fstest.MapFS{
			ProjectConfigName: {Data: []byte(`version: 1
mappings:
  - match: 'scripts/data.xml'
    transform: '{"sql": read("ignored/body.sql")}'
  - match: 'override.hcl'
    kind: sql
ignore: ['scripts/ignored']
`)},
			"scripts/data.xml": {Data: []byte("unused")},
			"override.hcl":     {Data: []byte("SELECT 1")},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(project.Files()).To(Equal([]ProjectFile{{
			ProjectSource: ProjectSource{Path: "override.hcl", ID: "override.sql", Kind: SQLContent},
			SQLRef:        &scripts.SQLRef{Path: "override.hcl", SHA256: scripts.SourceHash("SELECT 1")},
			BundlePath:    "override.sql", Content: "SELECT 1", Inputs: []string{"override.hcl"},
		}}))
	})

	It("reports the original source when a SQL header conflicts with the mapped phase", func() {
		project, err := LoadProject(fstest.MapFS{
			ProjectConfigName: {Data: []byte(`version: 1
mappings:
  - match: 'deploy.txt'
    transform: '{"sql": file.content, "phase": "post"}'
`)},
			"deploy.txt": {Data: []byte("-- phase: pre\nSELECT 1")},
		})
		Expect(err).NotTo(HaveOccurred())
		fsys, sources, _, err := project.Bundle()
		Expect(err).NotTo(HaveOccurred())
		_, err = scripts.Load(scripts.LoadOptions{FS: fsys, Sources: sources})
		Expect(err).To(MatchError(ContainSubstring(`script deploy.txt: SQL header phase "pre" conflicts with mapped phase "post"`)))
	})

	It("confines a companion read that follows a symlink", func() {
		dir := GinkgoT().TempDir()
		outside := filepath.Join(GinkgoT().TempDir(), "outside.sql")
		Expect(os.WriteFile(outside, []byte("SELECT 1"), 0600)).To(Succeed())
		Expect(os.Symlink(outside, filepath.Join(dir, "body.sql"))).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "source.xml"), []byte("<source/>"), 0600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, ProjectConfigName), []byte(`version: 1
mappings:
  - match: 'source.xml'
    transform: '{"sql": read("body.sql")}'
`), 0600)).To(Succeed())
		root, err := os.OpenRoot(dir)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(root.Close)
		_, err = LoadProject(root.FS())
		Expect(err).To(MatchError(ContainSubstring("source.xml: transform")))
		Expect(err).To(MatchError(ContainSubstring("escapes from parent")))
	})

	DescribeTable("reports invalid mappings with the affected source", func(rules, message string) {
		_, err := LoadProject(fstest.MapFS{
			ProjectConfigName: {Data: []byte("version: 1\nmappings:\n" + rules)},
			"a.sql":           {Data: []byte("SELECT 1")},
			"b.sql":           {Data: []byte("SELECT 2")},
		})
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("an overlap", "  - match: '*.sql'\n  - match: 'a.sql'\n", `a.sql matches both "*.sql" and "a.sql"`),
		Entry("duplicate IDs", "  - match: '*.sql'\n    transform: '{\"sql\": file.content, \"id\": \"same\"}'\n", `a.sql and b.sql have duplicate source ID "same"`),
		Entry("an escaping read", "  - match: 'a.sql'\n    transform: '{\"sql\": read(\"../body.sql\")}'\n", `read path "../body.sql" must be relative`),
		Entry("invalid XML", "  - match: 'a.sql'\n    transform: '{\"sql\": xmlpath(\"<root>\", \"/root\")}'\n", `xmlpath: invalid XML`),
		Entry("missing XML node", "  - match: 'a.sql'\n    transform: '{\"sql\": xmlpath(\"<root/>\", \"/missing\")}'\n", `expected one match, got 0`),
		Entry("a mismatched content kind", "  - match: 'a.sql'\n    transform: '{\"hcl\": file.content}'\n", `a.sql: transform returns hcl for a sql mapping`),
		Entry("invalid labels", "  - match: 'a.sql'\n    transform: '{\"sql\": file.content, \"labels\": {\"country\": 1}}'\n", `a.sql: invalid transform result`),
	)
})
