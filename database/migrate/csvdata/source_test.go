package csvdata

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/fstest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gstruct"
)

func TestCSVData(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "CSV migration sources")
}

var _ = Describe("CSV sources", func() {
	Describe("from a Git checkout", func() {
		var checkout string
		var root *os.Root

		BeforeEach(func(ctx SpecContext) {
			checkout = GinkgoT().TempDir()
			command := exec.CommandContext(ctx, "git", "init", "-q")
			command.Dir = checkout
			output, err := command.CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), "%s", output)
			Expect(os.Mkdir(filepath.Join(checkout, "data"), 0o700)).To(Succeed())
			root, err = os.OpenRoot(filepath.Join(checkout, "data"))
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(root.Close)
		})

		It("loads Git-visible mappings before reading CSV data and follows in-tree file links", func() {
			files := map[string]string{
				".gitignore":                ".tmp/\nignored.csv.yaml\n",
				"data/ignored.csv":          "ID\n2\n",
				"data/ignored.csv.yaml":     "invalid YAML",
				"data/.tmp/AS.csv.yaml":     "invalid YAML",
				"data/.tmp/orphan.csv.yaml": "invalid YAML",
				"data/AS.csv.yaml":          "version: 1\ntables:\n  dbo.Other: {sources: [mapped.csv]}\n",
				"data/mapped.csv":           "ID\n3\n",
				"rows.txt":                  "ID\n1\n",
				"sidecar.yaml":              "version: 1\ntable: dbo.Items\n",
			}
			for name, contents := range files {
				path := filepath.Join(checkout, name)
				Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
				Expect(os.WriteFile(path, []byte(contents), 0o600)).To(Succeed())
			}
			Expect(root.Symlink("../rows.txt", "items.csv")).To(Succeed())
			Expect(root.Symlink(filepath.Join(checkout, "sidecar.yaml"), "items.csv.yaml")).To(Succeed())
			Expect(root.Symlink("missing", ".tmp/scratch.csv")).To(Succeed())
			Expect(root.Symlink("missing", "unrelated-link")).To(Succeed())

			bundle, err := Load(context.Background(), Options{Files: Directory(root), Schema: "dbo"})
			Expect(err).NotTo(HaveOccurred())
			Expect(bundle.Files).To(HaveLen(2))
			Expect(bundle.Files[0]).To(gstruct.MatchFields(gstruct.IgnoreExtras, gstruct.Fields{
				"Path": Equal("items.csv"), "Table": Equal("dbo.Items"), "Route": Equal("sidecar"),
			}))
			Expect(bundle.Files[1].Path).To(Equal("mapped.csv"))
			Expect(bundle.Unmatched).To(Equal([]string{"ignored.csv"}))
		})

		It("rejects CSV and mapping links outside the checkout", func() {
			outside := filepath.Join(GinkgoT().TempDir(), "outside")
			Expect(os.WriteFile(outside, []byte("ID\n1\n"), 0o600)).To(Succeed())
			Expect(root.Symlink(outside, "items.csv")).To(Succeed())
			Expect(root.Symlink(outside, "items.csv.yaml")).To(Succeed())

			_, err := Load(context.Background(), Options{Files: Directory(root), Schema: "dbo"})
			Expect(err).To(MatchError(ContainSubstring("items.csv.yaml resolves outside")))
			Expect(root.Remove("items.csv.yaml")).To(Succeed())
			_, err = Load(context.Background(), Options{Files: Directory(root), Schema: "dbo"})
			Expect(err).To(MatchError(ContainSubstring("items.csv resolves outside")))
		})
	})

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

	It("distinguishes NULL, quoted tokens, quoted empties and unquoted blanks", func() {
		records, err := readRecords([]byte("ID,Blank,Empty,Null,Literal,Multiline\r\n001,,\"\",\\N,\"\\N\",\"one\r\ntwo\"\r\n"), ',')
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
