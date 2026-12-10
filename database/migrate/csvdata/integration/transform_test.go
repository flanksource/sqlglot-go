//go:build integration

package integration

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/flanksource/sqlglot-go/database/migrate/csvdata"
	"github.com/flanksource/sqlglot-go/database/migrate/scripts/sqlserver/sqlservertest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gexec"
)

var _ = Describe("CSV exec transformers", Ordered, func() {
	var db *sql.DB
	var dsn, transformer, dir string
	var root *os.Root

	BeforeAll(func(ctx SpecContext) {
		dsn = sqlservertest.DisposableDSN(ctx)
		var err error
		db, err = sql.Open("sqlserver", dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		transformer, err = gexec.Build("github.com/flanksource/sqlglot-go/database/migrate/csvdata/testdata/transformer")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(gexec.CleanupBuildArtifacts)
	}, NodeTimeout(3*time.Minute))

	write := func(name, contents string) {
		path := filepath.Join(dir, name)
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		Expect(os.WriteFile(path, []byte(contents), 0o600)).To(Succeed())
	}

	BeforeEach(func(ctx SpecContext) {
		dir = GinkgoT().TempDir()
		output, err := exec.CommandContext(ctx, "git", "init", "-q", dir).CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "%s", output)
		root, err = os.OpenRoot(dir)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(root.Close)
		write("AS.csv.yaml", `version: 1
tables:
  dbo.CsvTransformed:
    sources: [generated/items/Items.csv]
    key: [ID]
    delete: snapshot
    snapshotFiles: [generated/items/Items.csv]
transformers:
  items:
    command: [`+transformer+`]
    inputs: ['rules/*.xml']
    output: generated/items
`)
		write("rules/Auth.xml", "<first/>")
		_, err = db.ExecContext(ctx, `DROP TABLE IF EXISTS dbo.CsvTransformed;
CREATE TABLE dbo.CsvTransformed (ID int PRIMARY KEY, Inputs nvarchar(200) NOT NULL);
INSERT INTO dbo.CsvTransformed VALUES (1,N'<stale/>'),(2,N'<orphan/>');`)
		Expect(err).NotTo(HaveOccurred())
	})

	options := func() csvdata.Options {
		return csvdata.Options{Files: csvdata.Directory(root), Schema: "dbo", Transform: csvdata.TransformTarget{DSN: dsn, Driver: "sqlserver", Schema: "dbo"}}
	}
	rows := func(ctx SpecContext) map[int]string {
		result := map[int]string{}
		query, err := db.QueryContext(ctx, "SELECT ID, Inputs FROM dbo.CsvTransformed")
		Expect(err).NotTo(HaveOccurred())
		defer query.Close()
		for query.Next() {
			var id int
			var inputs string
			Expect(query.Scan(&id, &inputs)).To(Succeed())
			result[id] = inputs
		}
		Expect(query.Err()).NotTo(HaveOccurred())
		return result
	}

	It("plans and applies the generated snapshot, deleting rows the transformer no longer emits", func(ctx SpecContext) {
		plan, err := csvdata.Plan(ctx, db, options())
		Expect(err).NotTo(HaveOccurred())
		_, err = csvdata.Apply(ctx, db, csvdata.ApplyOptions{Options: options(), Artifact: plan, Hash: plan.Hash, Acks: plan.Acknowledgements(), LockTimeout: time.Second})
		Expect(err).NotTo(HaveOccurred())
		Expect(rows(ctx)).To(Equal(map[int]string{1: "<first/>"}))
	})

	It("rejects an apply whose transformer output changed after review", func(ctx SpecContext) {
		plan, err := csvdata.Plan(ctx, db, options())
		Expect(err).NotTo(HaveOccurred())
		write("rules/Auth.xml", "<second/>")
		_, err = csvdata.Apply(ctx, db, csvdata.ApplyOptions{Options: options(), Artifact: plan, Hash: plan.Hash, Acks: plan.Acknowledgements(), LockTimeout: time.Second})
		Expect(err).To(MatchError(ContainSubstring("CSV inputs or filters changed")))
		Expect(rows(ctx)).To(Equal(map[int]string{1: "<stale/>", 2: "<orphan/>"}))
	})
})
