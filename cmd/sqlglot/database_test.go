package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/sqlglot-go/database/history"
	"github.com/flanksource/sqlglot-go/database/migrate/workflow"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/zclconf/go-cty/cty"
)

var _ = Describe("standalone database commands", func() {
	It("parses typed bundle variables and rejects duplicate or invalid values", func() {
		values, err := workflow.Variables([]string{`prefix="app"`, `limit=10`, `enabled=true`})
		Expect(err).NotTo(HaveOccurred())
		Expect(cty.ObjectVal(values).RawEquals(cty.ObjectVal(map[string]cty.Value{"prefix": cty.StringVal("app"), "limit": cty.NumberIntVal(10), "enabled": cty.BoolVal(true)}))).To(BeTrue())
		_, err = workflow.Variables([]string{`prefix="app"`, `prefix="other"`})
		Expect(err).To(MatchError(ContainSubstring("duplicate variable")))
		_, err = workflow.Variables([]string{`limit=unknown`})
		Expect(err).To(MatchError(ContainSubstring("evaluate variable limit")))
	})
	It("inspects, plans, applies and repeats a saved SQLite artifact", func() {
		dir := GinkgoT().TempDir()
		dbPath := filepath.Join(dir, "cli.db")
		db, err := sql.Open("sqlite", dbPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(db.Ping()).To(Succeed())
		Expect(db.Close()).To(Succeed())
		desired := filepath.Join(dir, "desired.hcl")
		Expect(os.WriteFile(desired, []byte("schema \"main\" {}\ntable \"items\" {\n schema = schema.main\n column \"id\" { type = integer }\n}"), 0600)).To(Succeed())
		var stderr string
		run := func(args ...string) (string, error) {
			root := newRootCommand(strings.NewReader(""))
			out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
			root.SetOut(out)
			root.SetErr(errOut)
			root.SetArgs(append(args, "--no-color"))
			err := root.Execute()
			stderr = errOut.String()
			return out.String(), err
		}
		output, err := run("schema", "inspect", "--dsn", dbPath, "--snapshot")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("\"dialect\": \"sqlite\""))
		GinkgoT().Chdir(dir)
		output, err = run("migrate", "plan", "--dsn", dbPath, "--desired", desired)
		Expect(err).NotTo(HaveOccurred())
		var artifact engine.Artifact
		Expect(json.Unmarshal([]byte(output), &artifact)).To(Succeed(), "stdout carries the structured plan")
		Expect(artifact.Hash).NotTo(BeEmpty())
		Expect(artifact.Units).To(HaveLen(1))
		Expect(artifact.Changes).To(HaveLen(1))
		Expect(stderr).To(SatisfyAll(ContainSubstring("Plan for sqlite schema main"), ContainSubstring("+ CREATE TABLE"), ContainSubstring("Plan: 1 steps (0 destructive).")))
		Expect(strings.Count(stderr, "Plan saved to .sqlglot-go/plan.json")).To(Equal(1))
		root, err := os.OpenRoot(dir)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(root.Close)
		written, err := root.ReadFile(".sqlglot-go/plan.json")
		Expect(err).NotTo(HaveOccurred())
		Expect(written).To(MatchJSON(output), "the default plan file holds the structured plan")
		output, err = run("migrate", "apply", "--dsn", dbPath, ".sqlglot-go/plan.json")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("\"outcome\": \"applied\""))
		output, err = run("migrate", "apply", "--dsn", dbPath, ".sqlglot-go/plan.json")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("already-applied"))
		output, err = run("migrate", "review", ".sqlglot-go/plan.json")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(MatchJSON(written))
		Expect(stderr).To(ContainSubstring("+ CREATE TABLE"))
		Expect(stderr).NotTo(ContainSubstring("Plan saved to"))

		store, err := history.Open(historyPath)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(store.Close)
		recorded, err := store.List(GinkgoT().Context(), history.Filter{Connection: dbPath})
		Expect(err).NotTo(HaveOccurred())
		modes := []string{}
		for _, r := range recorded {
			var payload struct {
				Mode string `json:"mode"`
			}
			full, err := store.Get(GinkgoT().Context(), r.ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(json.Unmarshal(full.Payload, &payload)).To(Succeed())
			modes = append(modes, string(r.Kind)+" "+payload.Mode+" "+string(r.Status))
		}
		Expect(modes).To(ConsistOf("inspection  succeeded", "migration plan succeeded", "migration apply succeeded", "migration apply succeeded"))

		edited := strings.Replace(string(written), "CREATE TABLE", "CREATE TABLE IF NOT EXISTS", 1)
		Expect(os.WriteFile(filepath.Join(dir, ".sqlglot-go", "plan.json"), []byte(edited), 0600)).To(Succeed())
		_, err = run("migrate", "apply", "--dsn", dbPath, ".sqlglot-go/plan.json")
		Expect(err).To(MatchError(ContainSubstring("hash mismatch")), "an edited plan file fails its integrity hash")
	})
	It("inspects and lists a named connection from the connections directory", func() {
		dir := GinkgoT().TempDir()
		dbPath := filepath.Join(dir, "named.db")
		db, err := sql.Open("sqlite", dbPath)
		Expect(err).NotTo(HaveOccurred())
		_, err = db.Exec("CREATE TABLE widgets (id integer PRIMARY KEY)")
		Expect(err).NotTo(HaveOccurred())
		Expect(db.Close()).To(Succeed())
		GinkgoT().Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
		connectionsDir := filepath.Join(dir, "connections")
		Expect(os.Mkdir(connectionsDir, 0700)).To(Succeed())
		local := "apiVersion: mission-control.flanksource.com/v1\nkind: Connection\nspec: {type: sqlite, url: {value: '" + dbPath + "'}}\n"
		Expect(os.WriteFile(filepath.Join(connectionsDir, "local.yaml"), []byte(local), 0600)).To(Succeed())
		run := func(args ...string) (string, error) {
			root := newRootCommand(strings.NewReader(""))
			out := &bytes.Buffer{}
			root.SetOut(out)
			root.SetErr(out)
			root.SetArgs(args)
			err := root.Execute()
			return out.String(), err
		}
		output, err := run("schema", "inspect", "--dsn", "connection://local", "--connections-dir", connectionsDir, "--snapshot")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("widgets"))
		summaries, err := listConnections(ConnectionListOptions{Dir: connectionsDir})
		Expect(err).NotTo(HaveOccurred())
		Expect(summaries).To(Equal([]ConnectionSummary{{Name: "local", Type: "sqlite", Layer: "app", Source: filepath.Join(connectionsDir, "local.yaml")}}))
	})
	It("refuses a plan file made by an older version, asking for a new plan", func() {
		path := filepath.Join(GinkgoT().TempDir(), "old.json")
		old := `{"version":1,"schemas":["dbo"],"request":{"current":{"tables":[],"definitions":[]},"desired":{"tables":[],"definitions":[]}},"plan":{"steps":[],"changes":[]},"hash":"1f"}`
		Expect(os.WriteFile(path, []byte(old), 0600)).To(Succeed())
		root := newRootCommand(strings.NewReader(""))
		root.SetOut(&bytes.Buffer{})
		root.SetErr(&bytes.Buffer{})
		root.SetArgs([]string{"migrate", "review", path})
		Expect(root.Execute()).To(MatchError(ContainSubstring("made by an older version of sqlglot (a version 1 SQL Server artifact) and must be re-planned")))
	})
	It("requires a plan file before connecting", func() {
		root := newRootCommand(strings.NewReader(""))
		root.SetOut(&bytes.Buffer{})
		root.SetErr(&bytes.Buffer{})
		root.SetArgs([]string{"migrate", "apply", "--dsn", "missing.db"})
		Expect(root.Execute()).To(MatchError(ContainSubstring("a plan file is required: sqlglot migrate apply .sqlglot-go/plan.json")))
	})
	It("plans and applies a project in one invocation with -y", func() {
		dir := GinkgoT().TempDir()
		GinkgoT().Chdir(dir)
		db, err := sql.Open("sqlite", filepath.Join(dir, "target.db"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		_, err = db.Exec("CREATE TABLE obsolete (id integer)")
		Expect(err).NotTo(HaveOccurred())
		config := "version: 1\nconnections: {local: ./target.db}\nmappings: [{match: 'schema.hcl'}]\n"
		Expect(os.WriteFile(workflow.ProjectConfigName, []byte(config), 0600)).To(Succeed())
		desired := "schema \"public\" {}\ntable \"items\" {\n schema = schema.public\n column \"id\" { type = integer }\n}"
		Expect(os.WriteFile("schema.hcl", []byte(desired), 0600)).To(Succeed())

		root := newRootCommand(strings.NewReader(""))
		root.SetOut(&bytes.Buffer{})
		root.SetErr(&bytes.Buffer{})
		root.SetArgs([]string{"migrate", "apply", "-y", "--target", "local", "--allow-drops"})
		Expect(root.Execute()).To(Succeed())
		Expect(defaultPlanPath).NotTo(BeAnExistingFile())

		var tables string
		Expect(db.QueryRow("SELECT group_concat(name) FROM sqlite_schema WHERE name IN ('items', 'obsolete')").Scan(&tables)).To(Succeed())
		Expect(tables).To(Equal("items"))
	})
})
