// Package oipa adapts a rules deployment's SQL Server metadata and ledger.
package oipa

import (
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
)

const LedgerScope = "mission-control-oipa"

type Deployment struct {
	Environment string `json:"environment"`
	Country     string `json:"country"`
	Revision    string `json:"revision"`
	ForcePost   bool   `json:"forcePost,omitempty"`
}

var countries = map[string][2]string{
	"BW": {"BOT", "Botswana"},
	"KE": {"KEN", "Kenya"},
	"MW": {"MAL", "Malawi"},
	"SZ": {"ESW", "Eswatini"},
	"UG": {"UGA", "Uganda"},
	"ZW": {"ZIM", "Zimbabwe"},
}

func (d Deployment) Script() (scripts.Script, error) {
	if strings.TrimSpace(d.Environment) == "" || len([]rune(d.Environment)) > 128 {
		return scripts.Script{}, fmt.Errorf("OIPA deployment requires an environment label of at most 128 characters")
	}
	if _, err := hex.DecodeString(d.Revision); err != nil || (len(d.Revision) != 40 && len(d.Revision) != 64) {
		return scripts.Script{}, fmt.Errorf("OIPA deployment requires a full Git revision")
	}
	ordinal := strings.ToUpper(d.Country)
	country, ok := countries[ordinal]
	if ordinal != "" && !ok {
		return scripts.Script{}, fmt.Errorf("unsupported OIPA country %q", d.Country)
	}
	var values string
	if ordinal == "" {
		values = fmt.Sprintf("%s, %s", literal(d.Environment), literal(d.Revision))
	} else {
		values = fmt.Sprintf("%s, %s, %s, %s, %s", literal(country[1]), literal(country[0]), literal(ordinal),
			literal(d.Environment), literal(d.Revision))
	}
	const id = "oipa-deployment/current-environment"
	return scripts.Script{ID: id, Name: "Record OIPA deployment environment", Path: id + ".sql", Phase: scripts.Pre,
		Always: true, SQL: environmentSQL(ordinal != "", values)}, nil
}

func literal(value string) string {
	return "N'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func environmentSQL(country bool, values string) string {
	const table = `IF OBJECT_ID(N'dbo.AsEnv', N'U') IS NULL
    CREATE TABLE dbo.AsEnv (
        EnvKey varchar(32) NOT NULL PRIMARY KEY,
        CountryName nvarchar(128) NULL,
        CountryCode varchar(10) NULL,
        CountryCodeOrdinal varchar(2) NULL,
        Environment nvarchar(128) NOT NULL,
        Sha varchar(64) NULL,
        LastDeployed datetime2(7) NOT NULL DEFAULT SYSUTCDATETIME()
    );
IF COL_LENGTH(N'dbo.AsEnv', N'CountryCodeOrdinal') IS NULL
    ALTER TABLE dbo.AsEnv ADD CountryCodeOrdinal varchar(2) NULL;
GO
`
	columns := "Environment, Sha"
	assign := "Environment = source.Environment, Sha = source.Sha"
	insert := "source.Environment, source.Sha"
	if country {
		columns = "CountryName, CountryCode, CountryCodeOrdinal, " + columns
		assign = "CountryName = source.CountryName, CountryCode = source.CountryCode, CountryCodeOrdinal = source.CountryCodeOrdinal, " + assign
		insert = "source.CountryName, source.CountryCode, source.CountryCodeOrdinal, " + insert
	}
	return table + fmt.Sprintf(`MERGE dbo.AsEnv WITH (HOLDLOCK) AS target
USING (VALUES (%s)) AS source (%s)
ON target.EnvKey = 'current'
WHEN MATCHED THEN UPDATE SET %s, LastDeployed = SYSUTCDATETIME()
WHEN NOT MATCHED THEN INSERT (EnvKey, %s, LastDeployed) VALUES ('current', %s, SYSUTCDATETIME());`,
		values, columns, assign, columns, insert)
}
