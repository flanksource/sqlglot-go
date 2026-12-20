package mssqlcatalog_test

import (
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/flanksource/sqlglot-go/database/inspect/catalog/sqlserver"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("incremental routine inspection", func() {
	It("reads definitions only for changed routines and checks the digest again", func(ctx SpecContext) {
		db, m, err := sqlmock.New()
		Expect(err).NotTo(HaveOccurred())
		defer db.Close()
		cols := []string{"schema", "name", "type", "definition", "return"}
		m.ExpectQuery("HASHBYTES").WithArgs("dbo").WillReturnRows(sqlmock.NewRows(cols).AddRow("dbo", "first", "P", mssqlcatalog.DefinitionDigest("abc"), nil).AddRow("dbo", "second", "P", mssqlcatalog.DefinitionDigest("changed"), nil))
		m.ExpectQuery("o.name IN").WithArgs("dbo", "second").WillReturnRows(sqlmock.NewRows(cols).AddRow("dbo", "second", "P", "changed", nil))
		rows, err := mssqlcatalog.Routines(ctx, mssqlcatalog.FromDB(db), mssqlcatalog.Scope{Schema: "dbo", PriorDefinition: func(schema, name string) string { return "abc" }})
		Expect(err).NotTo(HaveOccurred())
		Expect(*rows[0].Definition).To(Equal("abc"))
		Expect(*rows[1].Definition).To(Equal("changed"))
		Expect(m.ExpectationsWereMet()).To(Succeed())
	})
})
