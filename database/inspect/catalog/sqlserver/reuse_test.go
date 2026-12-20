package mssqlcatalog_test

import (
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/flanksource/sqlglot-go/database/inspect/catalog/sqlserver"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("incremental routine inspection", func() {
	It("reuses a definition by content across schemas without fetching the body", func(ctx SpecContext) {
		db, mock, err := sqlmock.New()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() error {
			mock.ExpectClose()
			return db.Close()
		})
		const body = "CREATE PROCEDURE billing AS SELECT N'π'"
		digest := mssqlcatalog.DefinitionDigest(body)
		mock.ExpectQuery("HASHBYTES").WithArgs("tenant").WillReturnRows(
			sqlmock.NewRows([]string{"schema", "name", "type", "definition", "return"}).
				AddRow("tenant", "billing", "P", digest, nil))
		scope := mssqlcatalog.Scope{Schema: "tenant", DefinitionByDigest: func(key string) (string, bool, error) {
			Expect(key).To(Equal(digest))
			return body, true, nil
		}}
		rows, err := mssqlcatalog.Routines(ctx, mssqlcatalog.FromDB(db), scope)
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(HaveLen(1))
		Expect(rows[0].Definition).NotTo(BeNil())
		Expect(*rows[0].Definition).To(Equal(body))
		Expect(mock.ExpectationsWereMet()).To(Succeed())
	})

	It("reads definitions only for changed routines and checks the digest again", func(ctx SpecContext) {
		db, m, err := sqlmock.New()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() error {
			m.ExpectClose()
			return db.Close()
		})
		cols := []string{"schema", "name", "type", "definition", "return"}
		m.ExpectQuery("HASHBYTES").WithArgs("dbo").WillReturnRows(sqlmock.NewRows(cols).AddRow("dbo", "first", "P", mssqlcatalog.DefinitionDigest("abc"), nil).AddRow("dbo", "second", "P", mssqlcatalog.DefinitionDigest("changed"), nil))
		m.ExpectQuery("o.name IN").WithArgs("dbo", "second").WillReturnRows(sqlmock.NewRows(cols).AddRow("dbo", "second", "P", "changed", nil))
		rows, err := mssqlcatalog.Routines(ctx, mssqlcatalog.FromDB(db), mssqlcatalog.Scope{Schema: "dbo", PriorDefinition: func(schema, name string) string { return "abc" }})
		Expect(err).NotTo(HaveOccurred())
		Expect(*rows[0].Definition).To(Equal("abc"))
		Expect(*rows[1].Definition).To(Equal("changed"))
		Expect(m.ExpectationsWereMet()).To(Succeed())
	})

	DescribeTable("rejects definition drift or cache corruption",
		func(ctx SpecContext, hit bool, expectedError string) {
			db, mock, err := sqlmock.New()
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() error {
				mock.ExpectClose()
				return db.Close()
			})
			const oldBody = "CREATE PROCEDURE billing AS SELECT 1"
			const newBody = "CREATE PROCEDURE billing AS SELECT 2"
			cols := []string{"schema", "name", "type", "definition", "return"}
			mock.ExpectQuery("HASHBYTES").WithArgs("dbo").WillReturnRows(
				sqlmock.NewRows(cols).AddRow("dbo", "billing", "P", mssqlcatalog.DefinitionDigest(oldBody), nil))
			if !hit {
				mock.ExpectQuery("o.name IN").WithArgs("dbo", "billing").WillReturnRows(
					sqlmock.NewRows(cols).AddRow("dbo", "billing", "P", newBody, nil))
			}
			scope := mssqlcatalog.Scope{Schema: "dbo", DefinitionByDigest: func(string) (string, bool, error) {
				return newBody, hit, nil
			}}
			_, err = mssqlcatalog.Routines(ctx, mssqlcatalog.FromDB(db), scope)
			Expect(err).To(MatchError(ContainSubstring(expectedError)))
			Expect(mock.ExpectationsWereMet()).To(Succeed())
		},
		Entry("when a cached definition mismatches its digest", true, "cached definition digest mismatch"),
		Entry("when the fetched definition changed after probing", false, "changed during inspection"),
	)
})
