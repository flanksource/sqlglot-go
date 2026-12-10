package csvdata

import (
	"errors"

	"github.com/DATA-DOG/go-sqlmock"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CSV foreign key inspection", func() {
	It("preserves composite column order and groups equal names by constraint identity", func(ctx SpecContext) {
		db, mock, err := sqlmock.New()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			Expect(db.Close()).To(Succeed())
			Expect(mock.ExpectationsWereMet()).To(Succeed())
		})
		mock.ExpectBegin()
		mock.ExpectQuery(`ORDER BY f\.object_id, fc\.constraint_column_id`).WithArgs(42).WillReturnRows(
			sqlmock.NewRows([]string{"id", "name", "child", "parent", "delete", "update", "columns"}).
				AddRow(1, "FK_Parent", "dbo.Child", "dbo.Parent", 0, 1, "Region=Code").
				AddRow(1, "FK_Parent", "dbo.Child", "dbo.Parent", 0, 1, "Item&ID=ID").
				AddRow(2, "FK_Parent", "aux.Child", "dbo.Parent", 1, 0, "ParentID=ID"))
		mock.ExpectRollback()
		mock.ExpectClose()
		tx, err := db.BeginTx(ctx, nil)
		Expect(err).NotTo(HaveOccurred())
		table := metadata{Object: 42, Name: "dbo.Parent"}
		err = inspectRelationships(ctx, tx, &table)
		Expect(tx.Rollback()).To(Succeed())
		Expect(err).NotTo(HaveOccurred())
		Expect(table.Relations).To(Equal([]relationship{
			{Name: "FK_Parent", Child: "dbo.Child", Parent: "dbo.Parent", UpdateAction: 1, Columns: "Region=Code,Item&ID=ID"},
			{Name: "FK_Parent", Child: "aux.Child", Parent: "dbo.Parent", DeleteAction: 1, Columns: "ParentID=ID"},
		}))
	})

	It("names the table and catalog operation when the server rejects the query", func(ctx SpecContext) {
		db, mock, err := sqlmock.New()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			Expect(db.Close()).To(Succeed())
			Expect(mock.ExpectationsWereMet()).To(Succeed())
		})
		rejected := errors.New("SQL Server rejected the catalog query")
		mock.ExpectBegin()
		mock.ExpectQuery("FROM sys.foreign_keys").WithArgs(42).WillReturnError(rejected)
		mock.ExpectRollback()
		mock.ExpectClose()
		tx, err := db.BeginTx(ctx, nil)
		Expect(err).NotTo(HaveOccurred())
		err = inspectRelationships(ctx, tx, &metadata{Object: 42, Name: "dbo.Parent"})
		Expect(tx.Rollback()).To(Succeed())
		Expect(err).To(MatchError(ContainSubstring("inspect foreign keys for CSV table dbo.Parent")))
		Expect(errors.Is(err, rejected)).To(BeTrue())
	})
})
