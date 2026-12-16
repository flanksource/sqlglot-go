package main

import (
	"bytes"
	"context"
	"database/sql"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const localProjectSchema = `schema "public" {}
table "items" {
  schema = schema.public
  column "id" { type = integer }
}
`

var _ = Describe("migration project discovery", func() {
	It("resolves HTTP apply references only from mapped SQL in the server project", func() {
		dir := GinkgoT().TempDir()
		for name, content := range map[string]string{
			".sqlglot-go.yaml": "version: 1\nmappings: [{match: 'setup.sql'}]\n",
			"setup.sql":        "SELECT 1",
			"other.sql":        "SELECT 2",
		} {
			Expect(os.WriteFile(filepath.Join(dir, name), []byte(content), 0600)).To(Succeed())
		}
		ctx := context.WithValue(context.Background(), projectDirectoryKey{}, dir)
		req := httptest.NewRequestWithContext(ctx, "POST", "/", nil)
		opts := MigrationOptions{ArtifactContent: []byte(`{"kind":"sqlglot-go/script-plan","version":4,"bundle":{"scripts":[{"sqlRef":{"path":"setup.sql"}}]}}`)}
		Expect(loadHTTPMigrationProject(&opts, pathIsApplyPlanFile, req)).To(Succeed())
		Expect(opts.sqlFiles).NotTo(BeNil())
		Expect(fs.ReadFile(opts.sqlFiles, "setup.sql")).To(Equal([]byte("SELECT 1")))
		_, err := fs.ReadFile(opts.sqlFiles, "other.sql")
		Expect(err).To(MatchError(fs.ErrNotExist))
	})

	DescribeTable("uses the CSV root relative to the project config from a subdirectory", func(role pathRole, input MigrationOptions) {
		dir := GinkgoT().TempDir()
		Expect(os.Mkdir(filepath.Join(dir, ".git"), 0700)).To(Succeed())
		nested := filepath.Join(dir, "nested")
		Expect(os.Mkdir(nested, 0700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, ".sqlglot-go.yaml"), []byte("version: 1\ncsvRoot: ./data\n"), 0600)).To(Succeed())
		GinkgoT().Chdir(nested)

		opts, err := migrationInput(context.Background(), input, role)
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(opts.csvProjectDir, opts.CSVRoot)).To(Equal(filepath.Join(dir, "data")))
	},
		Entry("planning", pathsAreSources, MigrationOptions{}),
		Entry("applying a saved CSV plan", pathIsApplyPlanFile, MigrationOptions{ArtifactContent: []byte(`{"kind":"csv-data","version":1}`)}),
	)

	DescribeTable("selects the requested source in a project with a CSV root and schema mappings", func(input MigrationOptions, staged bool, csvRoot string) {
		dir := GinkgoT().TempDir()
		GinkgoT().Chdir(dir)
		config := "version: 1\ncsvRoot: data\nmappings: [{match: 'schema.hcl'}]\n"
		if staged {
			config += "stages: {prepare: {schema: true}}\n"
		}
		Expect(os.WriteFile(".sqlglot-go.yaml", []byte(config), 0600)).To(Succeed())
		Expect(os.WriteFile("schema.hcl", []byte(localProjectSchema), 0600)).To(Succeed())

		opts, err := migrationInput(context.Background(), input, pathsAreSources)
		Expect(err).NotTo(HaveOccurred())
		Expect(opts.CSVRoot).To(Equal(csvRoot))
		Expect(opts.project != nil).To(Equal(csvRoot == ""))
	},
		Entry("default project mappings", MigrationOptions{}, false, ""),
		Entry("default CSV in a staged project", MigrationOptions{}, true, "data"),
		Entry("configured stage", MigrationOptions{Stage: "prepare"}, true, ""),
		Entry("CSV phase", MigrationOptions{CSVPhase: "post-rules"}, false, "data"),
		Entry("CSV layer", MigrationOptions{Layer: []string{"region=*"}}, false, "data"),
		Entry("explicit CSV directory", MigrationOptions{CSVRoot: "override"}, false, "override"),
	)

	It("refuses to open a configured CSV root that points outside the project", func() {
		dir := GinkgoT().TempDir()
		GinkgoT().Chdir(dir)
		Expect(os.WriteFile(".sqlglot-go.yaml", []byte("version: 1\ncsvRoot: data\n"), 0600)).To(Succeed())
		Expect(os.Symlink(GinkgoT().TempDir(), "data")).To(Succeed())
		root := newRootCommand(strings.NewReader(""))
		root.SetOut(&bytes.Buffer{})
		root.SetErr(&bytes.Buffer{})
		root.SetArgs([]string{"migrate", "apply", "-y"})
		Expect(root.Execute()).To(MatchError(ContainSubstring("escapes from parent")))
	})

	It("prefers the current folder's config over the working tree root", func() {
		dir := GinkgoT().TempDir()
		Expect(os.Mkdir(filepath.Join(dir, ".git"), 0700)).To(Succeed())
		current := filepath.Join(dir, "nested")
		Expect(os.Mkdir(current, 0700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, ".sqlglot-go.yaml"), []byte("version: 1\nconnections: {dev: 'connection://root-dev'}\n"), 0600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(current, ".sqlglot-go.yaml"), []byte("version: 1\nconnections: {dev: 'connection://nested-dev'}\n"), 0600)).To(Succeed())
		project, err := discoverMigrationProject(current)
		Expect(err).NotTo(HaveOccurred())
		Expect(project.dir).To(Equal(current))
		opts := MigrationOptions{Target: "dev"}
		Expect(project.resolveAlias(&opts)).To(Succeed())
		Expect(opts.DSN).To(Equal("connection://nested-dev"))
	})

	It("plans the Git root project and resolves a target relative to its YAML from a subdirectory", func() {
		dir := GinkgoT().TempDir()
		Expect(os.Mkdir(filepath.Join(dir, ".git"), 0700)).To(Succeed())
		nested := filepath.Join(dir, "nested")
		Expect(os.Mkdir(nested, 0700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, ".sqlglot-go.yaml"), []byte("version: 1\nmappings: [{match: 'schema.hcl'}]\nconnections: {dev: './dev.db'}\n"), 0600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "schema.hcl"), []byte(localProjectSchema), 0600)).To(Succeed())
		db, err := sql.Open("sqlite", filepath.Join(dir, "dev.db"))
		Expect(err).NotTo(HaveOccurred())
		Expect(db.Ping()).To(Succeed())
		Expect(db.Close()).To(Succeed())
		cwd, err := os.Getwd()
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Chdir(nested)).To(Succeed())
		DeferCleanup(os.Chdir, cwd)

		root := newRootCommand(strings.NewReader(""))
		var stdout bytes.Buffer
		root.SetOut(&stdout)
		root.SetErr(&bytes.Buffer{})
		root.SetArgs([]string{"migrate", "plan", "--target", "dev", "--out", filepath.Join(dir, "plan.json")})
		Expect(root.Execute()).To(Succeed())
		Expect(stdout.String()).To(SatisfyAll(ContainSubstring("CREATE TABLE"), ContainSubstring(`"path": "schema.hcl"`)))
	})
})
