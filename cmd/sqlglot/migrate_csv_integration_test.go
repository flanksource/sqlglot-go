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
		Expect(run("apply", apply...)).To(Succeed())
		var after string
		Expect(db.QueryRowContext(ctx, "SELECT Label FROM dbo.AsCode WHERE ID=1").Scan(&after)).To(Succeed())
		Expect(after).To(Equal("regional"))
		var remaining int
		Expect(db.QueryRowContext(ctx, "SELECT COUNT(*) FROM dbo.AsCode").Scan(&remaining)).To(Succeed())
		Expect(remaining).To(Equal(1))
		secondPlan := filepath.Join(GinkgoT().TempDir(), "second.json")
		Expect(run("plan", slices.Concat(args, selection, []string{"--out", secondPlan})...)).To(Succeed())
		second, err := os.ReadFile(secondPlan)
		Expect(err).NotTo(HaveOccurred())
		Expect(json.Unmarshal(second, &plan)).To(Succeed())
		Expect(plan.Tables).To(HaveLen(1))
		Expect([]int{plan.Tables[0].Inserts, plan.Tables[0].Updates, plan.Tables[0].ExplicitDeletes}).
			To(Equal([]int{0, 0, 0}))
	})
})

func runCSVMigrationCLI(ctx context.Context, command string, args ...string) error {
	arguments := append([]string{"migrate", command}, args...)
	if binary := os.Getenv("SQLGLOT_TEST_BINARY"); binary != "" {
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
