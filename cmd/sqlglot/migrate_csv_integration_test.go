//go:build integration

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/csvdata"
	"github.com/flanksource/sqlglot-go/database/migrate/scripts/sqlserver/sqlservertest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("reviewed CSV replay through the CLI", func() {
	It("requires acknowledgement and rejects phase, layer, source and target drift", func(ctx SpecContext) {
		dsn := sqlservertest.DisposableDSN(ctx)
		db, err := sql.Open("sqlserver", dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		_, err = db.ExecContext(ctx, `CREATE TABLE dbo.AsCode (ID int NOT NULL PRIMARY KEY, Label nvarchar(100));
INSERT INTO dbo.AsCode (ID, Label) VALUES (1, N'old'), (2, N'remove');`)
		Expect(err).NotTo(HaveOccurred())

		directory := GinkgoT().TempDir()
		config := `version: 1
defaults: {tablePattern: '^(?P<table>AsCode)(_[A-Z]{2})?\.csv$'}
layers:
  country: {values: [MW], match: ['**/*_${value}.csv'], valuePattern: '[A-Z]{2}'}
`
		base := "ID,Label,$delete\n1,shared,false\n2,,true\n"
		baseFile := filepath.Join(directory, "AsCode.csv")
		Expect(os.WriteFile(filepath.Join(directory, "AS.csv.yaml"), []byte(config), 0600)).To(Succeed())
		Expect(os.WriteFile(baseFile, []byte(base), 0600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(directory, "AsCode_MW.csv"), []byte("ID,Label\n1,regional\n"), 0600)).To(Succeed())
		planFile := filepath.Join(GinkgoT().TempDir(), "review.json")
		args := []string{"--dsn", dsn, "--csv-root", directory}
		selection := []string{"--layer", "country=none,MW", "--csv-phase", "pre-rules"}
		run := func(command string, args ...string) error { return runCSVMigrationCLI(ctx, command, args...) }
		Expect(run("plan", slices.Concat(args, selection, []string{"--out", planFile})...)).To(Succeed())
		Expect(run("review", planFile)).To(Succeed())
		file, err := os.ReadFile(planFile)
		Expect(err).NotTo(HaveOccurred())
		var plan csvdata.Artifact
		Expect(json.Unmarshal(file, &plan)).To(Succeed())
		Expect(plan.Acknowledgements()).To(HaveLen(1))
		apply := slices.Concat(args, selection, []string{planFile})
		Expect(run("apply", apply...)).To(MatchError(ContainSubstring("exact reviewed delete acknowledgements")))
		Expect(run("apply", append(slices.Clone(apply), "--ack", plan.Acknowledgements()[0]+"0")...)).
			To(MatchError(ContainSubstring("exact reviewed delete acknowledgements")))
		apply = append(apply, "--ack", plan.Acknowledgements()[0])
		var before string
		Expect(db.QueryRowContext(ctx, "SELECT Label FROM dbo.AsCode WHERE ID=1").Scan(&before)).To(Succeed())
		Expect(before).To(Equal("old"))
		Expect(run("apply", append(args, "--layer", "country=none", "--csv-phase", "pre-rules", planFile, "--ack", plan.Acknowledgements()[0])...)).To(MatchError(ContainSubstring("inputs or filters changed")))
		Expect(run("apply", append(args, "--layer", "country=none,MW", "--csv-phase", "post-rules", planFile, "--ack", plan.Acknowledgements()[0])...)).To(MatchError(ContainSubstring("artifact scope does not match")))
		Expect(os.WriteFile(baseFile, []byte(strings.Replace(base, "shared", "edited", 1)), 0600)).To(Succeed())
		Expect(run("apply", apply...)).To(MatchError(ContainSubstring("inputs or filters changed")))
		Expect(os.WriteFile(baseFile, []byte(base), 0600)).To(Succeed())
		_, err = db.ExecContext(ctx, "UPDATE dbo.AsCode SET Label=N'drift' WHERE ID=2")
		Expect(err).NotTo(HaveOccurred())
		Expect(run("apply", apply...)).To(MatchError(ContainSubstring("row state changed")))
		_, err = db.ExecContext(ctx, "UPDATE dbo.AsCode SET Label=N'remove' WHERE ID=2")
		Expect(err).NotTo(HaveOccurred())
		GinkgoT().Chdir(directory)
		Expect(os.WriteFile(".sqlglot-go.yaml", []byte("version: 1\ncsvRoot: .\n"), 0600)).To(Succeed())
		configuredArgs := []string{"--dsn", dsn}
		Expect(run("apply", slices.Concat(configuredArgs, selection, []string{planFile, "--ack", plan.Acknowledgements()[0]})...)).To(Succeed())
		var after string
		Expect(db.QueryRowContext(ctx, "SELECT Label FROM dbo.AsCode WHERE ID=1").Scan(&after)).To(Succeed())
		Expect(after).To(Equal("regional"))
		var remaining int
		Expect(db.QueryRowContext(ctx, "SELECT COUNT(*) FROM dbo.AsCode").Scan(&remaining)).To(Succeed())
		Expect(remaining).To(Equal(1))
		secondPlan := filepath.Join(GinkgoT().TempDir(), "second.json")
		Expect(run("plan", slices.Concat(configuredArgs, selection, []string{"--out", secondPlan})...)).To(Succeed())
		second, err := os.ReadFile(secondPlan)
		Expect(err).NotTo(HaveOccurred())
		Expect(json.Unmarshal(second, &plan)).To(Succeed())
		Expect(plan.Tables).To(HaveLen(1))
		Expect([]int{plan.Tables[0].Inserts, plan.Tables[0].Updates, plan.Tables[0].ExplicitDeletes}).
			To(Equal([]int{0, 0, 0}))
	})
})

var _ = Describe("one-shot CSV deployment through the CLI", func() {
	It("applies every layer and phase with -y when no filter is given", func(ctx SpecContext) {
		dsn := sqlservertest.DisposableDSN(ctx)
		db, err := sql.Open("sqlserver", dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		_, err = db.ExecContext(ctx, `CREATE TABLE dbo.ItemType (ID int NOT NULL PRIMARY KEY, Label nvarchar(100));
CREATE TABLE dbo.ItemLabel (ID int NOT NULL PRIMARY KEY, Label nvarchar(100), TypeID int REFERENCES dbo.ItemType(ID));
INSERT INTO dbo.ItemLabel (ID, Label) VALUES (1, N'old');`)
		Expect(err).NotTo(HaveOccurred())

		dir := GinkgoT().TempDir()
		GinkgoT().Chdir(dir)
		Expect(os.Mkdir("data", 0700)).To(Succeed())
		config := fmt.Appendf(nil, "version: 1\ncsvRoot: data\nconnections: {dev: %q}\nmappings: [{match: 'schema.hcl'}]\nstages: {prepare: {schema: true}}\n", dsn)
		Expect(os.WriteFile(".sqlglot-go.yaml", config, 0600)).To(Succeed())
		Expect(os.WriteFile("schema.hcl", []byte(localProjectSchema), 0600)).To(Succeed())
		mapping := `version: 1
layers:
  region: {values: [east, west], match: ['**/*_${value}.csv']}
tables:
  dbo.ItemType: {sources: ['types_east.csv'], phase: pre-rules}
  dbo.ItemLabel: {sources: ['labels_west.csv'], phase: post-rules}
`
		Expect(os.WriteFile("data/AS.csv.yaml", []byte(mapping), 0600)).To(Succeed())
		Expect(os.WriteFile("data/types_east.csv", []byte("ID,Label\n7,Stationery\n"), 0600)).To(Succeed())
		Expect(os.WriteFile("data/labels_west.csv", []byte("ID,Label,TypeID,$delete\n1,,,true\n2,Pencil,7,false\n"), 0600)).To(Succeed())
		Expect(runCSVMigrationCLI(ctx, "apply", "-y", "--target", "dev")).To(Succeed())
		Expect(defaultPlanPath).NotTo(BeAnExistingFile())

		var labels string
		Expect(db.QueryRowContext(ctx, "SELECT STRING_AGG(Label, ',') FROM dbo.ItemLabel").Scan(&labels)).To(Succeed())
		Expect(labels).To(Equal("Pencil"))
		var types string
		Expect(db.QueryRowContext(ctx, "SELECT STRING_AGG(Label, ',') FROM dbo.ItemType").Scan(&types)).To(Succeed())
		Expect(types).To(Equal("Stationery"))
	})
})

func runCSVMigrationCLI(ctx context.Context, command string, args ...string) error {
	arguments := append([]string{"migrate", command}, args...)
	if binary := os.Getenv("SQLGLOT_TEST_BINARY"); binary != "" {
		arguments = append([]string{"--history", historyPath}, arguments...)
		output, err := exec.CommandContext(ctx, binary, arguments...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, output)
		}
		return nil
	}
	root := newRootCommand(strings.NewReader(""))
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs(arguments)
	return root.ExecuteContext(ctx)
}
