package main

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/clicky/entity"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("exec", func() {
	var dbPath string

	run := func(stdin string, args ...string) (string, error) {
		root := newRootCommand(strings.NewReader(stdin))
		out := &bytes.Buffer{}
		root.SetOut(out)
		root.SetErr(&bytes.Buffer{})
		root.SetArgs(append([]string{"exec", "--dsn", dbPath, "--no-color"}, args...))
		err := root.Execute()
		return out.String(), err
	}

	BeforeEach(func() {
		dbPath = filepath.Join(GinkgoT().TempDir(), "exec.db")
		db, err := sql.Open("sqlite", dbPath)
		Expect(err).NotTo(HaveOccurred())
		_, err = db.Exec("CREATE TABLE items (id integer, label text); INSERT INTO items VALUES (2, 'two'), (1, 'one')")
		Expect(err).NotTo(HaveOccurred())
		Expect(db.Close()).To(Succeed())
	})

	It("runs a query as written, keeping column order, duplicate names and NULL", func() {
		output, err := run("", "--format", "json", "SELECT label, id, id, NULL AS missing FROM items ORDER BY id")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(MatchJSON(`{"batches": [{"index": 1, "resultSets": [
			{"columns": ["label", "id", "id", "missing"], "rows": [["one", 1, 1, null], ["two", 2, 2, null]]}
		]}]}`))
	})

	It("prints every column of a result set as a table", func() {
		output, err := run("", "SELECT label, id AS n, id * 10 AS n FROM items ORDER BY id")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(MatchRegexp(`(?s)label.*n.*n.*one.*1.*10.*two.*2.*20`))
	})

	It("writes from a file or stdin", func() {
		path := filepath.Join(GinkgoT().TempDir(), "insert.sql")
		Expect(os.WriteFile(path, []byte("INSERT INTO items VALUES (3, 'three')"), 0600)).To(Succeed())
		_, err := run("", "--file", path)
		Expect(err).NotTo(HaveOccurred())
		_, err = run("DELETE FROM items WHERE id = 1")
		Expect(err).NotTo(HaveOccurred())
		output, err := run("", "--format", "json", "SELECT id FROM items ORDER BY id")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring(`"rows"`))
		Expect(strings.Join(strings.Fields(output), "")).To(ContainSubstring(`"rows":[[2],[3]]`))
	})

	It("fails on a SQL error, a missing target and two SQL sources", func() {
		_, err := run("", "SELECT nope FROM items")
		Expect(err).To(MatchError(ContainSubstring("no such column: nope")))
		_, err = run("", "--file", "x.sql", "SELECT 1")
		Expect(err).To(MatchError(ContainSubstring("one SQL source")))
		dbPath = ""
		_, err = run("", "SELECT 1")
		Expect(err).To(MatchError(ContainSubstring("dsn is required")))
	})

	It("is never served over HTTP", func() {
		cmd, _, err := newRootCommand(strings.NewReader("")).Find([]string{"exec"})
		Expect(err).NotTo(HaveOccurred())
		Expect(cmd.Name()).To(Equal("exec"))
		Expect(entity.IsLocalOnly(cmd)).To(BeTrue())
	})

	It("splits SQL Server scripts at GO and sends other dialects whole", func() {
		Expect(execBatches("sqlserver", "SELECT 1\nGO\nSELECT 'GO'\nGO\n")).To(Equal([]string{"SELECT 1", "SELECT 'GO'"}))
		Expect(execBatches("postgres", "SELECT 1; SELECT 2")).To(Equal([]string{"SELECT 1; SELECT 2"}))
		_, err := execBatches("sqlserver", "SELECT '$(password)'")
		Expect(err).To(HaveOccurred())
	})

	DescribeTable("renders driver values by column type",
		func(databaseType string, value, expected any) {
			Expect(execValue(databaseType, value)).To(Equal(expected))
		},
		Entry("decimal text", "DECIMAL", []byte("12.50"), "12.50"),
		Entry("binary", "VARBINARY", []byte{0x02, 0xff}, "0x02FF"),
		Entry("GUID in SQL Server byte order", "UNIQUEIDENTIFIER",
			[]byte{0x03, 0x02, 0x01, 0x00, 0x05, 0x04, 0x07, 0x06, 8, 9, 10, 11, 12, 13, 14, 15}, "00010203-0405-0607-0809-0A0B0C0D0E0F"),
		Entry("number", "INT", int64(7), int64(7)),
	)
})
