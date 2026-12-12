//go:build integration

package integration

import (
	"database/sql"
	"testing/fstest"
	"time"

	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/task"
	"github.com/flanksource/sqlglot-go/database/migrate/csvdata"
	"github.com/flanksource/sqlglot-go/database/migrate/scripts/sqlserver/sqlservertest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CSV rollback scope and optional snapshots", Ordered, func() {
	var db *sql.DB
	BeforeAll(func(ctx SpecContext) { db = sqlservertest.OpenDisposable(ctx) }, NodeTimeout(3*time.Minute))

	DescribeTable("rolls back a table whose delete fails after an insert", func(ctx SpecContext, config string, committed int) {
		_, err := db.ExecContext(ctx, `DROP TABLE IF EXISTS dbo.CsvDependent, dbo.CsvBlocked, dbo.CsvIndependent;
CREATE TABLE dbo.CsvBlocked (ID int PRIMARY KEY);
CREATE TABLE dbo.CsvDependent (ID int PRIMARY KEY REFERENCES dbo.CsvBlocked(ID));
CREATE TABLE dbo.CsvIndependent (ID int PRIMARY KEY);
INSERT INTO dbo.CsvBlocked VALUES (2);
INSERT INTO dbo.CsvDependent VALUES (2);`)
		Expect(err).NotTo(HaveOccurred())
		options := csvdata.Options{Schema: "dbo", Files: fstest.MapFS{
			"AS.csv.yaml": {Data: []byte("version: 1\n" + config + `tables:
  dbo.CsvBlocked: {sources: [blocked.csv]}
  dbo.CsvIndependent: {sources: [independent.csv]}
`)},
			"blocked.csv":     {Data: []byte("ID,$delete\n1,false\n2,true\n")},
			"independent.csv": {Data: []byte("ID\n1\n")},
		}}
		planning := clicky.StartGroup[struct{}]("CSV planning", task.WithGroupContext(ctx), task.WithNoRender())
		plan, err := csvdata.Plan(planning.Context(), db, options)
		Expect(err).NotTo(HaveOccurred())
		request := csvdata.ApplyOptions{Options: options, Artifact: plan, Hash: plan.Hash, LockTimeout: time.Second}
		_, err = csvdata.Apply(ctx, db, request)
		Expect(err).To(MatchError(ContainSubstring("delete acknowledgements")))
		request.Acks = plan.Acknowledgements()
		_, err = db.ExecContext(ctx, "INSERT INTO dbo.CsvIndependent VALUES (1)")
		Expect(err).NotTo(HaveOccurred())
		_, err = csvdata.Apply(ctx, db, request)
		Expect(err).To(MatchError(ContainSubstring("row state changed")))
		_, err = db.ExecContext(ctx, "DELETE FROM dbo.CsvIndependent WHERE ID=1")
		Expect(err).NotTo(HaveOccurred())
		applying := clicky.StartGroup[struct{}]("CSV application", task.WithGroupContext(ctx), task.WithNoRender())
		applied, err := csvdata.Apply(applying.Context(), db, request)
		Expect(err).To(MatchError(ContainSubstring("dbo.CsvBlocked: CSV delete rejected")))
		Expect(applied).To(HaveLen(committed), "apply error was %v", err)
		if committed != 0 {
			Expect(err.Error()).To(ContainSubstring("dbo.CsvIndependent"))
			Expect(applied[0].Table).To(Equal("dbo.CsvIndependent"))
		}
		var blocked, independent int
		Expect(db.QueryRowContext(ctx, `SELECT (SELECT SUM(ID) FROM dbo.CsvBlocked),
(SELECT COUNT(*) FROM dbo.CsvIndependent)`).Scan(&blocked, &independent)).To(Succeed())
		Expect([]int{blocked, independent}).To(Equal([]int{2, committed}))

		Expect(csvSteps(planning.Group)).To(Equal([]string{
			"Load CSV sources=" + string(task.StatusSuccess),
			"Compare CSV tables=" + string(task.StatusSuccess),
			"Compare CSV table dbo.CsvBlocked=" + string(task.StatusSuccess),
			"Compare CSV table dbo.CsvIndependent=" + string(task.StatusSuccess),
		}))
		independentStatus := task.StatusFailed
		if committed != 0 {
			independentStatus = task.StatusSuccess
		}
		Expect(csvSteps(applying.Group)).To(Equal([]string{
			"Check reviewed CSV sources=" + string(task.StatusSuccess),
			"Apply CSV phase pre-rules=" + string(task.StatusFailed),
			"Recheck CSV tables=" + string(task.StatusSuccess),
			"Apply CSV table dbo.CsvBlocked=" + string(task.StatusFailed),
			"Apply CSV table dbo.CsvIndependent=" + string(independentStatus),
		}))
	},
		Entry("existing phase default", "", 0),
		Entry("table scope commits the other table", "rollbackOptions: {scope: table}\n", 1),
	)

	It("snapshots only with the exact base selection and preserves omitted rows in an overlay-only apply", func(ctx SpecContext) {
		_, err := db.ExecContext(ctx, `CREATE TABLE dbo.CsvOptional (ID int PRIMARY KEY);
INSERT INTO dbo.CsvOptional VALUES (1),(2);`)
		Expect(err).NotTo(HaveOccurred())
		files := fstest.MapFS{
			"AS.csv.yaml": {Data: []byte(`version: 1
layers:
  country: {values: [MW], match: ['**/*.${value}.csv']}
tables:
  dbo.CsvOptional:
    sources: [data.csv, data-extra.csv, 'data.*.csv']
    delete: snapshot-if-base
    snapshotFiles: [data.csv]
`)},
			"data.MW.csv": {Data: []byte("ID\n3\n")},
		}
		options := csvdata.Options{Files: files, Schema: "dbo", Filters: map[string]string{"country": "none,MW"}}
		overlay, err := csvdata.Plan(ctx, db, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(overlay.Tables).To(ConsistOf(MatchFieldsForCounts(1, 0, 0, 0, 0)))
		_, err = csvdata.Apply(ctx, db, csvdata.ApplyOptions{Options: options, Artifact: overlay, Hash: overlay.Hash, LockTimeout: time.Second})
		Expect(err).NotTo(HaveOccurred())
		files["data.csv"] = &fstest.MapFile{Data: []byte("ID\n1\n")}
		snapshot, err := csvdata.Plan(ctx, db, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(snapshot.Tables).To(ConsistOf(MatchFieldsForCounts(0, 0, 0, 1, 2)))
		files["data-extra.csv"] = &fstest.MapFile{Data: []byte("ID\n4\n")}
		_, err = csvdata.Plan(ctx, db, options)
		Expect(err).To(MatchError(ContainSubstring("exactly the declared base files")))
		delete(files, "data-extra.csv")
		delete(files, "data.MW.csv")
		files["data.csv"] = &fstest.MapFile{Data: []byte("ID\n")}
		_, err = csvdata.Plan(ctx, db, options)
		Expect(err).To(MatchError(ContainSubstring("requires an effective upsert")))
	})
})

func csvSteps(group *task.Group) []string {
	var steps []string
	for _, child := range group.GetTasks() {
		current := child.GetTask()
		steps = append(steps, current.Name()+"="+string(current.Status()))
	}
	return steps
}
