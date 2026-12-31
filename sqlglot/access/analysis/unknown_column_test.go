package analysis_test

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/sqlglot-go/sqlglot/access/analysis"
)

var _ = Describe("an unqualified column the described tables may hold", func() {
	described := describedColumns{
		"customers": "id name regionid status", "regions": "id label", "orders": "id customerid amount status",
	}
	parse := func(query, dialect string) *analysis.Statement {
		statement, err := analysis.Parse(query, dialect, described)
		Expect(err).NotTo(HaveOccurred())
		return statement
	}
	unknown := func(statement *analysis.Statement) []string {
		found := []string{}
		for _, column := range statement.Unknown {
			var tables []string
			for _, table := range column.Tables {
				tables = append(tables, table.Type)
			}
			found = append(found, column.Column+" in "+strings.Join(tables, ", "))
		}
		return found
	}
	columns := func(statement *analysis.Statement) []string {
		found := []string{}
		for _, event := range statement.Events {
			if event.Ref.NodeType == "column" {
				found = append(found, event.Mode+" "+event.Ref.Type+"."+event.Ref.Field)
			}
		}
		return found
	}

	DescribeTable("is unknown when no table in reach holds it, naming those looked in", func(query string, expected ...string) {
		Expect(unknown(parse(query, "tsql"))).To(Equal(expected))
	},
		Entry("one table", "SELECT Flag FROM Customers", "Flag in Customers"),
		Entry("a join, once however often it is read",
			"SELECT Flag FROM Customers c JOIN Regions r ON r.Id = c.RegionId WHERE flag = 1", "Flag in Customers, Regions"),
		Entry("a correlated subquery, from the inside out",
			"SELECT 1 FROM Customers c WHERE EXISTS (SELECT 1 FROM Orders o WHERE o.CustomerId = c.Id AND Flag = 1)", "Flag in Orders, Customers"),
		Entry("an APPLY, which sees the tables before it",
			"SELECT 1 FROM Customers c CROSS APPLY (SELECT TOP 1 Flag FROM Orders WHERE CustomerId = c.Id) o", "Flag in Orders, Customers"),
		Entry("a derived table, which does not",
			"SELECT 1 FROM Customers c JOIN (SELECT CustomerId, RegionId FROM Orders) o ON o.CustomerId = c.Id", "RegionId in Orders"),
		Entry("a CTE, which does not see the query using it",
			"WITH o AS (SELECT Label FROM Orders) SELECT 1 FROM Regions r JOIN o ON 1 = 1", "Label in Orders"),
		Entry("UPDATE ... FROM", "UPDATE c SET Name = Flag FROM Customers c JOIN Regions r ON r.Id = c.RegionId WHERE Other = 1",
			"Flag in Customers, Regions", "Other in Customers, Regions"),
		Entry("DELETE ... FROM", "DELETE c FROM Customers c JOIN Regions r ON r.Id = c.RegionId WHERE Flag = 1", "Flag in Customers, Regions"),
		Entry("MERGE", "MERGE Customers AS t USING Orders AS s ON t.Id = CustomerId AND Flag = 1 WHEN MATCHED THEN UPDATE SET t.Name = Other;",
			"Flag in Customers, Orders", "Other in Customers, Orders"),
		Entry("the SELECT of an INSERT, which does not see the table inserted into",
			"INSERT INTO Customers (Id, Name) SELECT Id, Name FROM Orders", "Name in Orders"),
	)

	DescribeTable("is not unknown while something in reach may hold it", func(query string) {
		Expect(unknown(parse(query, "tsql"))).To(BeEmpty())
	},
		Entry("two tables hold it", "SELECT Status FROM Customers c JOIN Orders o ON o.CustomerId = c.Id"),
		Entry("a table that is not described", "SELECT Flag FROM Customers c JOIN Elsewhere e ON e.Id = c.Id"),
		Entry("an undescribed table of the enclosing query", "SELECT 1 FROM Elsewhere WHERE EXISTS (SELECT 1 FROM Orders WHERE Flag = 1)"),
		Entry("a temporary table", "SELECT Flag FROM Customers c JOIN #Picked p ON p.Id = c.Id"),
		Entry("a table variable", "SELECT Flag FROM Customers c JOIN @Picked p ON p.Id = c.Id"),
		Entry("a table-valued function", "SELECT Flag FROM Customers c CROSS APPLY dbo.Flags(c.Id) f"),
		Entry("a CTE", "WITH f AS (SELECT 1 AS Flag) SELECT Flag FROM Customers c JOIN f ON 1 = 1"),
		Entry("a derived table", "SELECT Flag FROM Customers c JOIN (SELECT CustomerId, 1 AS Flag FROM Orders) o ON o.CustomerId = c.Id"),
		Entry("a derived table's name beside its *", "SELECT Flag FROM (SELECT *, 1 AS Flag FROM Orders) o"),
		Entry("a column an UNPIVOT makes", "SELECT Entry FROM Customers UNPIVOT (Entry FOR Kind IN (Name, Status)) u JOIN Regions r ON r.Id = u.RegionId"),
		Entry("a select-list name in ORDER BY", "SELECT c.Name AS Flag FROM Customers c JOIN Regions r ON r.Id = c.RegionId ORDER BY Flag"),
		Entry("a UNION's output in its ORDER BY", "SELECT Name AS Flag FROM Customers UNION SELECT Label FROM Regions ORDER BY Flag"),
		Entry("a UNION's output in its ORDER BY, where the last arm reads one table", "SELECT Name AS Flag FROM Customers UNION ALL SELECT Label FROM Regions UNION ALL SELECT Amount FROM Orders ORDER BY Flag DESC"),
		Entry("no table at all", "SELECT Flag"),
	)

	DescribeTable("is not one of T-SQL's own words", func(query string) {
		Expect(unknown(parse(query, "tsql"))).To(BeEmpty())
	},
		Entry("a sequence", "SELECT NEXT VALUE FOR CustomerNumber, Name FROM Customers"),
		Entry("a date part", "SELECT DATEADD(day, 1, Name), DATEDIFF(MONTH, Name, Name), DATEDIFF_BIG(ms, Name, Name), DATEPART(weekday, Name), DATENAME(dw, Name), DATETRUNC(week, Name) FROM Customers"),
		Entry("a type", "SELECT CAST(Name AS sysname), CONVERT(VARCHAR, Name), TRY_CONVERT(date, Name), CAST(Name AS dbo.Label) FROM Customers"),
		Entry("a collation, a hint and an option", "SELECT TOP (1) WITH TIES Name COLLATE Latin1_General_CI_AS FROM Customers WITH (NOLOCK, INDEX(IX_Name)) ORDER BY Name OPTION (RECOMPILE, MAXDOP 1)"),
		Entry("a window", "SELECT ROW_NUMBER() OVER (PARTITION BY Status ORDER BY Name ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW) FROM Customers"),
		Entry("FOR XML", "SELECT STUFF((SELECT ',' + Name FROM Customers FOR XML PATH(''), TYPE).value('.', 'nvarchar(max)'), 1, 1, '') FROM Regions"),
		Entry("a niladic function", "SELECT CURRENT_TIMESTAMP, CURRENT_USER, SYSTEM_USER, @@ROWCOUNT, {fn curdate()} FROM Customers"),
		Entry("a time zone", "SELECT Name AT TIME ZONE 'UTC' FROM Customers"),
		Entry("STRING_AGG", "SELECT STRING_AGG(Name, ',') WITHIN GROUP (ORDER BY Name) FROM Customers"),
		Entry("MERGE's action and rows", "MERGE Customers AS t USING Orders AS s ON t.Id = s.CustomerId WHEN MATCHED THEN DELETE OUTPUT $action, inserted.Id, deleted.Id;"),
		Entry("DEFAULT", "UPDATE Customers SET Name = DEFAULT"),
	)

	DescribeTable("belongs to the one table holding it", func(query string, expected ...string) {
		statement := parse(query, "tsql")
		Expect(unknown(statement)).To(BeEmpty())
		Expect(columns(statement)).To(ConsistOf(expected))
	},
		Entry("in a join", "SELECT Label FROM Customers c JOIN Regions r ON r.Id = RegionId", "read Regions.Label", "read Regions.Id", "read Customers.RegionId"),
		Entry("in an UPDATE ... FROM", "UPDATE c SET Name = Label FROM Customers c JOIN Regions r ON r.Id = c.RegionId",
			"write Customers.Name", "read Regions.Label", "read Regions.Id", "read Customers.RegionId"),
		Entry("in the enclosing query", "SELECT 1 FROM Customers WHERE EXISTS (SELECT 1 FROM Orders WHERE CustomerId = RegionId)",
			"read Orders.CustomerId", "read Customers.RegionId"),
	)

	It("is a select-list name where the dialect groups by one", func() {
		Expect(unknown(parse("SELECT lower(name) AS flag FROM customers GROUP BY flag", "postgres"))).To(BeEmpty())
	})

	It("is left alone when no tables are described", func() {
		statement, err := analysis.Parse("SELECT Flag FROM Customers", "tsql", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(unknown(statement)).To(BeEmpty())
		Expect(columns(statement)).To(Equal([]string{"read Customers.Flag"}))
	})
})
