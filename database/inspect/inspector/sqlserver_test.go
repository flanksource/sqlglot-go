package inspector

import (
	"github.com/DATA-DOG/go-sqlmock"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SQL Server parameter type spelling", func() {
	DescribeTable("spells the declared type the way CREATE PROCEDURE wrote it",
		func(typ sqlServerType, want string) {
			Expect(typ.Spelling()).To(Equal(want))
		},
		Entry("varchar keeps its byte width", sqlServerType{Name: "varchar", MaxLength: 2}, "varchar(2)"),
		Entry("nvarchar width is characters, half its bytes", sqlServerType{Name: "nvarchar", MaxLength: 100}, "nvarchar(50)"),
		Entry("nvarchar(max) reports -1 bytes", sqlServerType{Name: "nvarchar", MaxLength: -1}, "nvarchar(max)"),
		Entry("varbinary(max)", sqlServerType{Name: "varbinary", MaxLength: -1}, "varbinary(max)"),
		Entry("decimal carries precision and scale", sqlServerType{Name: "decimal", Precision: 18, Scale: 2}, "decimal(18,2)"),
		Entry("datetime2 carries its fractional scale", sqlServerType{Name: "datetime2", Scale: 3}, "datetime2(3)"),
		Entry("a fixed-size type stays bare", sqlServerType{Name: "uniqueidentifier", MaxLength: 16}, "uniqueidentifier"),
		Entry("int ignores its catalogue precision", sqlServerType{Name: "int", MaxLength: 4, Precision: 10}, "int"),
		Entry("a table type is schema-qualified", sqlServerType{Name: "SpawnActivityFieldList", Schema: "dbo", UserDefined: true, MaxLength: -1}, "dbo.SpawnActivityFieldList"),
		Entry("an alias type is schema-qualified, never widened", sqlServerType{Name: "Flag", Schema: "audit", UserDefined: true, MaxLength: 1}, "audit.Flag"),
	)
})

func TestSQLServer(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "SQL Server inspection") }

var _ = Describe("complete SQL Server inspection", func() {
	It("preserves temporal precision, identity, defaults and collation and only flags single-column uniqueness", func(ctx SpecContext) {
		db, m, err := sqlmock.New()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() error {
			m.ExpectClose()
			return db.Close()
		})
		m.ExpectQuery("DATETIME_PRECISION.*collation_name.*sys.identity_columns.*sys.default_constraints.*UNIQUE.*HAVING COUNT").WithArgs("dbo").WillReturnRows(sqlmock.NewRows(make([]string, 21)).
			AddRow("Orders", "id", "bigint", 0, nil, 1, nil, 19, 0, 1, 0, true, 8, 19, 0, nil, 100, 2, false, false, "").
			AddRow("Orders", "opened", "datetime2", 0, "sysdatetime()", 2, nil, nil, 3, 0, 0, false, 8, 0, 3, "df_opened", nil, nil, false, false, "").
			AddRow("Orders", "label", "nvarchar", 1, nil, 3, 10, nil, nil, 0, 0, false, 20, 0, 0, nil, nil, nil, false, false, "Latin1_General_CI_AS"))
		cols, err := NewSQLServer(db).GetColumns(ctx, "dbo")
		Expect(err).NotTo(HaveOccurred())
		Expect(cols[0].Identity).To(Equal(&Identity{Seed: 100, Increment: 2}))
		Expect(cols[1].DefaultName).To(Equal("df_opened"))
		Expect(*cols[1].NumericScale).To(Equal(3))
		Expect(cols[2].Collation).To(Equal("Latin1_General_CI_AS"))
	})
	It("reads partition counts and ordered index details at compatibility level 100", func(ctx SpecContext) {
		db, m, err := sqlmock.New()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() error {
			m.ExpectClose()
			return db.Close()
		})
		i := NewSQLServer(db)
		m.ExpectQuery("SUM.*sys.partitions.*index_id IN").WithArgs("dbo", "table").WillReturnRows(sqlmock.NewRows(make([]string, 6)).AddRow("dbo", "Orders", "BASE TABLE", "", nil, 44))
		tables, err := i.GetTables(ctx, "dbo", "table")
		Expect(err).NotTo(HaveOccurred())
		Expect(*tables[0].RowCount).To(Equal(int64(44)))
		m.ExpectQuery("ORDER BY ic2.key_ordinal FOR XML PATH.*filter_definition").WillReturnRows(sqlmock.NewRows(make([]string, 8)).AddRow("Orders", "ix", false, false, "id", "CLUSTERED", "id > 0", false))
		m.ExpectQuery("is_included_column.*is_descending_key").WillReturnRows(sqlmock.NewRows(make([]string, 6)).AddRow("Orders", "ix", "id", 1, false, true).AddRow("Orders", "ix", "status", 0, true, false))
		indexes, err := i.GetIndexes(ctx, "dbo")
		Expect(err).NotTo(HaveOccurred())
		Expect(indexes[0].Included).To(Equal([]string{"status"}))
		Expect(indexes[0].Descending).To(Equal([]string{"id"}))
		Expect(indexes[0].IsClustered).To(BeTrue())
		Expect(sqlServerTriggersQuery).To(ContainSubstring("FOR XML PATH"))
	})
	It("reads output and readonly parameter flags and qualified types", func(ctx SpecContext) {
		db, m, err := sqlmock.New()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() error {
			m.ExpectClose()
			return db.Close()
		})
		m.ExpectQuery("p.max_length.*p.is_output.*p.is_readonly.*SCHEMA_NAME").WillReturnRows(sqlmock.NewRows(make([]string, 11)).AddRow("proc", "@names", "Names", 1, -1, 0, 0, false, true, true, "app").AddRow("proc", "@out", "nvarchar", 2, 80, 0, 0, true, false, false, "sys"))
		params, err := NewSQLServer(db).GetProcParams(ctx, "dbo")
		Expect(err).NotTo(HaveOccurred())
		Expect(params[0].SQLType).To(Equal("app.Names"))
		Expect(params[0].IsReadOnly).To(BeTrue())
		Expect(params[1].SQLType).To(Equal("nvarchar(40)"))
		Expect(params[1].IsOutput).To(BeTrue())
	})
})
