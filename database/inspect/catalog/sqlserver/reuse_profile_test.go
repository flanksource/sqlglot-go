package mssqlcatalog_test

import (
	"database/sql/driver"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/flanksource/sqlglot-go/database/inspect/catalog/sqlserver"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SQL Server routine reuse profile", func() {
	It("measures fetched definitions across two matching databases and one changed routine", func(ctx SpecContext) {
		const count = 604
		routines := make([]string, count)
		for i := range routines {
			routines[i] = fmt.Sprintf("CREATE PROCEDURE billing_%03d @PolicyID int AS\nBEGIN\n%sEND", i,
				strings.Repeat("  SELECT Premium, Status FROM dbo.Policy WHERE PolicyID = @PolicyID;\n", 30))
		}
		shared := map[string]string{}
		for _, phase := range []struct {
			name       string
			database   string
			hits       int
			definition int
		}{
			{name: "cold", database: "first", definition: count},
			{name: "cross-database", database: "second", hits: count},
			{name: "one change", database: "second", hits: count - 1, definition: 1},
		} {
			if phase.name == "one change" {
				routines[count-1] += "\n-- Revised billing policy"
			}
			db, mock, err := sqlmock.New()
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() error {
				mock.ExpectClose()
				return db.Close()
			})
			cols := []string{"schema", "name", "type", "definition", "return"}
			digests, bodies := sqlmock.NewRows(cols), sqlmock.NewRows(cols)
			fullBytes, fetchedBytes := 0, 0
			for index, body := range routines {
				name := fmt.Sprintf("billing_%03d", index)
				digest := mssqlcatalog.DefinitionDigest(body)
				digests.AddRow("dbo", name, "P", digest, nil)
				size := len(utf16.Encode([]rune(body))) * 2
				fullBytes += size
				if _, found := shared[digest]; !found {
					bodies.AddRow("dbo", name, "P", body, nil)
					fetchedBytes += size
				}
			}
			mock.ExpectQuery("HASHBYTES").WithArgs("dbo").WillReturnRows(digests)
			queries := 1
			switch phase.definition {
			case count:
				for low := 0; low < count; low += 500 {
					batch := sqlmock.NewRows(cols)
					args := []driver.Value{"dbo"}
					for index := low; index < min(low+500, count); index++ {
						name := fmt.Sprintf("billing_%03d", index)
						batch.AddRow("dbo", name, "P", routines[index], nil)
						args = append(args, name)
					}
					mock.ExpectQuery("o.name IN").WithArgs(args...).WillReturnRows(batch)
					queries++
				}
			case 1:
				mock.ExpectQuery("o.name IN").WithArgs("dbo", fmt.Sprintf("billing_%03d", count-1)).WillReturnRows(bodies)
				queries++
			}
			hits, misses := 0, 0
			started := time.Now()
			rows, err := mssqlcatalog.Routines(ctx, mssqlcatalog.FromDB(db), mssqlcatalog.Scope{Schema: "dbo", DefinitionByDigest: func(digest string) (string, bool, error) {
				body, found := shared[digest]
				if found {
					hits++
				} else {
					misses++
				}
				return body, found, nil
			}})
			elapsed := time.Since(started)
			Expect(err).NotTo(HaveOccurred())
			Expect(mock.ExpectationsWereMet()).To(Succeed())
			Expect(rows).To(HaveLen(count))
			Expect(hits).To(Equal(phase.hits))
			Expect(misses).To(Equal(phase.definition))
			for i, row := range rows {
				Expect(row.Definition).NotTo(BeNil())
				Expect(*row.Definition).To(Equal(routines[i]))
				shared[mssqlcatalog.DefinitionDigest(*row.Definition)] = *row.Definition
			}
			AddReportEntry(phase.name, fmt.Sprintf("database=%s queries=%d hits=%d misses=%d definition_bytes=%d full_definition_bytes=%d elapsed=%s",
				phase.database, queries, hits, misses, fetchedBytes, fullBytes, elapsed), ReportEntryVisibilityAlways)
		}
	})
})
