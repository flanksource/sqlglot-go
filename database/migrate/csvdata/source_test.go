package csvdata

import (
	"context"
	"testing"
	"testing/fstest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestCSVData(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "CSV migration sources")
}

var _ = Describe("CSV sources", func() {
	DescribeTable("loads shared CSV migration and export settings with strict validation", func(setting, diagnostic string) {
		files := fstest.MapFS{
			ConfigName: {Data: []byte(`version: 1
tables:
  dbo.Rates:
    sources: [rates.csv]
    filter: Description IS NOT NULL AND Description NOT LIKE 'Draft%'
    export:
      partition: [Description]
      path: 'rates/{Description}/rates.csv'
      describe: [Description]
      match: [Description, Criteria]
      normalize: {partition: [GroupID], row: [RowID]}
      overrideRoot: region
` + setting + `layers:
  region: {values: [US], match: ['**/*_${value}.csv']}
`)},
			"rates.csv": {Data: []byte("RowID,Description,Criteria\n1,Current,Base\n")},
		}
		bundle, err := Load(context.Background(), Options{Files: files, Schema: "dbo"})
		if diagnostic != "" {
			Expect(err).To(MatchError(ContainSubstring(diagnostic)))
			return
		}
		Expect(err).NotTo(HaveOccurred())
		Expect(bundle.Files).To(HaveLen(1))
		Expect(bundle.Files[0].Table).To(Equal("dbo.Rates"))
		Expect(bundle.tableFilters["dbo.Rates"].columns).To(Equal([]string{"description"}))
	},
		Entry("a CSV mapping with row filter and export routing", "", ""),
		Entry("an unknown export option", "      other: true\n", "field other not found"),
	)

	DescribeTable("rejects filters outside the target row", func(filter string) {
		_, err := compileRowFilter(filter)
		Expect(err).To(HaveOccurred())
	},
		Entry("a subquery", "EXISTS (SELECT 1 FROM dbo.Other)"),
		Entry("a qualified column", "Rates.Description IS NOT NULL"),
		Entry("an incomplete expression", "Description LIKE"),
	)

	DescribeTable("counts the physical lines of a captured CSV source", func(body string, lines int) {
		files := fstest.MapFS{
			"Items.csv.yaml": {Data: []byte("version: 1\ntable: dbo.Items\n")},
			"Items.csv":      {Data: []byte(body)},
		}
		bundle, err := Load(context.Background(), Options{Files: files, Schema: "dbo"})
		Expect(err).NotTo(HaveOccurred())
		Expect(bundle.Files).To(HaveLen(1))
		Expect(bundle.Files[0].sourceLines).To(Equal(lines))
	},
		Entry("LF with a final newline", "ID\n1\n2\n", 3),
		Entry("CRLF with a multiline field and no final newline", "ID,Label\r\n1,\"first\r\nsecond\"\r\n2,last", 4),
		Entry("bare CR", "ID\r1\r2\r", 3),
		Entry("header only", "ID", 1),
	)

	DescribeTable("selects every layer value by default and honors configured or explicit filters", func(config string, filters map[string]string, expected []string) {
		files := fstest.MapFS{
			ConfigName: {Data: []byte(`version: 1
defaults: {tablePattern: '(?P<table>Items)(_[A-Z]{2})?\.csv'}
layers:
  country:
    values: [BW, KE]
    match: ['**/*_${value}.csv']
` + config)},
			"Items.csv":    {Data: []byte("ID\n1\n")},
			"Items_BW.csv": {Data: []byte("ID\n2\n")},
			"Items_KE.csv": {Data: []byte("ID\n3\n")},
		}
		bundle, err := Load(context.Background(), Options{Files: files, Schema: "dbo", Filters: filters})
		Expect(err).NotTo(HaveOccurred())
		var paths []string
		for _, file := range bundle.Files {
			paths = append(paths, file.Path)
		}
		Expect(paths).To(Equal(expected))
	},
		Entry("omitted filters", "", map[string]string(nil), []string{"Items.csv", "Items_BW.csv", "Items_KE.csv"}),
		Entry("configured selection", "    defaultFilter: none\n", map[string]string(nil), []string{"Items.csv"}),
		Entry("CLI selection overrides YAML", "    defaultFilter: none\n", map[string]string{"country": "KE"}, []string{"Items_KE.csv"}),
	)

	It("routes table-named files and filters independent tags", func() {
		files := fstest.MapFS{
			"AS.csv.yaml": {Data: []byte(`version: 1
defaults:
  tablePattern: '^(.*/)?(?P<table>AsCode)(_[A-Z]{2})?\.csv$'
layers:
  country: {values: [BW, KE], match: ['**/*_${value}.csv'], valuePattern: '[A-Z]{2}'}
  env: {values: [dev, qa], match: ['overrides/${value}/**/*.csv']}
`)},
			"AsCode.csv":                  {Data: []byte("ID,Name\n1,Shared\n")},
			"AsCode_BW.csv":               {Data: []byte("ID,Name\n1,Botswana\n")},
			"AsCode_KE.csv":               {Data: []byte("ID,Name\n1,Kenya\n")},
			"overrides/dev/AsCode_BW.csv": {Data: []byte("ID,Name\n1,Development\n")},
			"overrides/qa/AsCode_BW.csv":  {Data: []byte("ID,Name\n1,QA\n")},
		}
		bundle, err := Load(context.Background(), Options{Files: files, Schema: "dbo", Filters: map[string]string{"country": "none,BW", "env": "!dev"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(bundle.Files).To(HaveLen(3))
		Expect(bundle.Files[2].Tags).To(Equal(map[string]string{"country": "BW", "env": "qa"}))
		Expect(bundle.Files[2].Table).To(Equal("dbo.AsCode"))
	})

	It("distinguishes NULL, quoted tokens, quoted empties and unquoted blanks in standard mode", func() {
		records, err := readRecords([]byte("ID,Blank,Empty,Null,Literal,Multiline\r\n001,,\"\",\\N,\"\\N\",\"one\r\ntwo\"\r\n"), Settings{Delimiter: ",", Dialect: "standard"})
		Expect(err).NotTo(HaveOccurred())
		settings := ValueSettings{Blank: "sql-null", NullTokens: []string{`\N`}}
		values := make([]any, 0, len(records[1]))
		for _, cell := range records[1] {
			value, err := settings.decode(cell)
			Expect(err).NotTo(HaveOccurred())
			values = append(values, value)
		}
		Expect(values).To(Equal([]any{"001", nil, "", nil, `\N`, "one\ntwo"}))
	})

	It("decodes translation fields using the default dialect and column value rules", func() {
		files := fstest.MapFS{
			ConfigName: {Data: []byte(`version: 1
defaults:
  delimiter: '~'
  values: {blank: sql-null, nullTokens: ['null'], nullTokenCase: insensitive}
tables:
  dbo.AsTranslation:
    sources: [AsTranslation.csv]
    values:
      columns:
        TranslationValue:
          nullTokens: []
`)},
			"AsTranslation.csv": {Data: []byte("ID~TRANSLATIONKEY~TRANSLATIONVALUE\r\n" +
				"1~Fee applies unless \\~Die Option \"Gebühr erlassen\" ist aktiviert.\r\n" +
				"2~Transfer date required~\"Transferdatum\" ist ein Pflichtfeld.\r\n" +
				"3~Multiline label~ \"  Auf der ersten Zeile ~ \"\"Name\"\"\r\nund der zweiten Zeile  \" \r\n" +
				"4~Zero~Null\r\n" +
				"5~No translation~\"\"\r\n")},
		}
		bundle, err := Load(context.Background(), Options{Files: files, Schema: "dbo"})
		Expect(err).NotTo(HaveOccurred())
		Expect(bundle.Files).To(HaveLen(1))
		columns := map[string]column{
			"id":               {Name: "ID", Type: "nvarchar"},
			"translationkey":   {Name: "TRANSLATIONKEY", Type: "nvarchar"},
			"translationvalue": {Name: "TRANSLATIONVALUE", Type: "nvarchar"},
		}
		rows, err := fileRecords(bundle.Files[0], columns, []string{"ID"}, map[string]bool{})
		Expect(err).NotTo(HaveOccurred())
		values := make([]map[string]any, 0, len(rows))
		for _, row := range rows {
			values = append(values, row.values)
		}
		Expect(values).To(Equal([]map[string]any{
			{"ID": "1", "TRANSLATIONKEY": `Fee applies unless \`, "TRANSLATIONVALUE": "Die Option Gebühr erlassen ist aktiviert."},
			{"ID": "2", "TRANSLATIONKEY": "Transfer date required", "TRANSLATIONVALUE": "Transferdatum ist ein Pflichtfeld."},
			{"ID": "3", "TRANSLATIONKEY": "Multiline label", "TRANSLATIONVALUE": "Auf der ersten Zeile ~ \"Name\"\nund der zweiten Zeile"},
			{"ID": "4", "TRANSLATIONKEY": "Zero", "TRANSLATIONVALUE": "Null"},
			{"ID": "5", "TRANSLATIONKEY": "No translation", "TRANSLATIONVALUE": nil},
		}))
	})

	It("invalidates reviews made before the default dialect changed", func() {
		mapping := []byte("version: 1\ntables:\n  dbo.Items:\n    sources: [Items.csv]\n")
		body := []byte("ID,Name\n1,Item\n")
		files := fstest.MapFS{ConfigName: {Data: mapping}, "Items.csv": {Data: body}}
		bundle, err := Load(context.Background(), Options{Files: files, Schema: "dbo"})
		Expect(err).NotTo(HaveOccurred())
		previousHash := jsonDigest(map[string]string{ConfigName: digest(mapping), "Items.csv": digest(body)})
		Expect(bundle.Hash).NotTo(Equal(previousHash))
	})

	DescribeTable("reports a source position for invalid CSV records", func(dialect, input, diagnostic string) {
		_, err := readRecords([]byte(input), Settings{Delimiter: "~", Dialect: dialect})
		Expect(err).To(MatchError(ContainSubstring(diagnostic)))
	},
		Entry("rejects inline quotes in standard mode", "standard", "ID~Label\n1~Fee \"waived\"\n", `bare " in non-quoted-field`),
		Entry("reports the start of an unterminated field in lenient mode", "lenient", "ID~Label\r1~Normal\r2~Unclosed \"span\rcontinued\r", "CSV line 3: unterminated quoted CSV field"),
		Entry("rejects inconsistent field counts in lenient mode", "lenient", "ID~Label\n1~\"Fee waived\"~extra\n", "CSV line 2: got 3 fields, want 2"),
	)

	It("requires explicitly typed empty values for numeric, date and identifier columns", func() {
		for _, typ := range []string{"int", "date", "uniqueidentifier"} {
			_, err := (column{Type: typ}).bind("")
			Expect(err).To(MatchError(ContainSubstring("empty string is incompatible")))
		}
		Expect((column{Type: "nvarchar"}).bind("")).To(Equal(""))
	})

	It("does not interpret sibling variants as an overwrite order", func() {
		work := tableWork{rows: []inputRow{
			{source: "base.csv", tags: map[string]string{"country": "none", "env": "none"}},
			{source: "bw.csv", tags: map[string]string{"country": "BW", "env": "none"}},
			{source: "qa.csv", tags: map[string]string{"country": "none", "env": "qa"}},
			{source: "bw-qa.csv", tags: map[string]string{"country": "BW", "env": "qa"}},
		}}
		rows := []rowState{{record: 1}, {record: 2}, {record: 3}, {record: 4}}
		_, err := work.winner(rows[:3])
		Expect(err).To(MatchError(ContainSubstring("conflicting CSV layers in bw.csv and qa.csv")))
		selected, err := work.winner(rows)
		Expect(err).NotTo(HaveOccurred())
		Expect(selected.record).To(Equal(4))
	})
})
