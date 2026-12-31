package analysis_test

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/sqlglot-go/sqlglot/access/analysis"
)

// describedColumns are the columns of each table, space-separated.
type describedColumns map[string]string

func (d describedColumns) Holds(_, _, table, column string) (bool, bool) {
	columns, known := d[strings.ToLower(table)]
	return strings.Contains(" "+columns+" ", " "+strings.ToLower(column)+" "), known
}

var _ = Describe("a pivoted source", func() {
	read := func(query string, columns analysis.Columns) []string {
		statement, err := analysis.Parse(query, "tsql", columns)
		Expect(err).NotTo(HaveOccurred())
		var found []string
		for _, event := range statement.Events {
			name := event.Ref.Type
			if event.Ref.NodeType == "column" {
				name += "." + event.Ref.Field
			}
			found = append(found, event.Mode+" "+name)
		}
		return found
	}

	DescribeTable("reads the columns its clause names from the table, and none of the columns it makes", func(query string, expected ...string) {
		Expect(read(query, nil)).To(ConsistOf(expected))
		Expect(read(query, describedColumns{
			"customers": "id firstname lastname regionid", "regions": "id", "sales": "id amount quarter regionid",
		})).To(ConsistOf(expected))
	},
		Entry("UNPIVOT", `SELECT Label, Entry FROM Customers UNPIVOT (Entry FOR Label IN (FirstName, LastName)) AS u WHERE Id = @id`,
			"read Customers", "read Customers.FirstName", "read Customers.LastName", "read Customers.Id"),
		Entry("UNPIVOT, by its alias", `SELECT u.Label, u.Entry, u.Id FROM Customers c UNPIVOT (Entry FOR Label IN (FirstName)) AS u`,
			"read Customers", "read Customers.FirstName", "read Customers.Id"),
		Entry("UNPIVOT beside a joined table", `SELECT u.Entry, r.Id FROM Customers UNPIVOT (Entry FOR Label IN (FirstName, LastName)) AS u JOIN Regions r ON r.Id = u.RegionId`,
			"read Customers", "read Regions", "read Customers.FirstName", "read Customers.LastName", "read Regions.Id", "read Customers.RegionId"),
		Entry("UNPIVOT of a derived table", `SELECT Label, Entry FROM (SELECT FirstName AS Given, LastName FROM Customers) c UNPIVOT (Entry FOR Label IN (Given, LastName)) AS u`,
			"read Customers", "read Customers.FirstName", "read Customers.LastName"),
		Entry("UNPIVOT inside a derived table", `SELECT d.Entry, d.Id FROM (SELECT * FROM Customers UNPIVOT (Entry FOR Label IN (FirstName)) AS u) d`,
			"read Customers", "read Customers.FirstName", "read Customers.Id"),
		Entry("PIVOT", `SELECT p.RegionId, p.Q1, p.Q2 FROM Sales s PIVOT (SUM(Amount) FOR Quarter IN (Q1, Q2)) AS p`,
			"read Sales", "read Sales.Amount", "read Sales.Quarter", "read Sales.RegionId"),
	)
})
