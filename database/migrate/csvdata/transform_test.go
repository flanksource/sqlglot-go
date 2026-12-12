package csvdata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing/fstest"

	"github.com/flanksource/sqlglot-go/internal/tablescope"
	"github.com/flanksource/sqlglot-go/migrate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gexec"
	"github.com/onsi/gomega/gstruct"
)

var transformerBinary string

var _ = BeforeSuite(func() {
	var err error
	transformerBinary, err = gexec.Build("github.com/flanksource/sqlglot-go/database/migrate/csvdata/testdata/transformer")
	Expect(err).NotTo(HaveOccurred())
})

var _ = AfterSuite(gexec.CleanupBuildArtifacts)

var _ = Describe("CSV transformers", func() {
	const target = "sqlserver://sa:secret@localhost:1433?database=acme"
	var dir, record string
	var root *os.Root

	write := func(files map[string]string) {
		for name, contents := range files {
			path := filepath.Join(dir, name)
			Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
			Expect(os.WriteFile(path, []byte(contents), 0o600)).To(Succeed())
		}
	}
	mapping := func(mode string) string {
		return `version: 1
layers:
  country: {values: [BW, KE], match: ['**/*_${value}.csv']}
tables:
  dbo.Items: {sources: [generated/items/Items.csv], key: [ID], phase: post-rules}
transformers:
  items:
    command: [` + transformerBinary + `]
    inputs: ['rules/**/Auth*.xml']
    output: generated/items
    options: {mode: ` + mode + `, record: ` + record + `}
`
	}
	load := func(transform TransformTarget) (Bundle, error) {
		return Load(context.Background(), Options{Files: Disk(root), Schema: "dbo", Phase: "post-rules",
			Filters: map[string]string{"country": "none,BW"}, Transform: transform})
	}
	db := TransformTarget{DSN: target, Driver: "sqlserver", Schema: "dbo"}

	BeforeEach(func(ctx SpecContext) {
		dir = GinkgoT().TempDir()
		record = filepath.Join(GinkgoT().TempDir(), "requests.jsonl")
		command := exec.CommandContext(ctx, "git", "init", "-q")
		command.Dir = dir
		output, err := command.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "%s", output)
		root, err = os.OpenRoot(dir)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(root.Close)
		write(map[string]string{"rules/Auth.xml": "<base/>", "rules/pc/Auth.dev.xml": "<dev/>", "rules/Other.xml": "<other/>"})
	})

	requests := func() []TransformRequest {
		records, err := os.OpenRoot(filepath.Dir(record))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(records.Close)
		body, err := records.ReadFile(filepath.Base(record))
		Expect(err).NotTo(HaveOccurred())
		var result []TransformRequest
		for _, line := range bytes.Split(bytes.TrimSpace(body), []byte("\n")) {
			var request TransformRequest
			Expect(json.Unmarshal(line, &request)).To(Succeed())
			result = append(result, request)
		}
		return result
	}

	It("runs each transformer once with the request contract and routes its CSVs", func() {
		write(map[string]string{ConfigName: mapping("echo")})
		bundle, err := load(db)
		Expect(err).NotTo(HaveOccurred())

		canonical, err := filepath.EvalSymlinks(dir)
		Expect(err).NotTo(HaveOccurred())
		sent := requests()
		Expect(sent).To(HaveLen(1))
		Expect(sent[0]).To(gstruct.MatchAllFields(gstruct.Fields{
			"Transformer": Equal("items"),
			"Source":      Equal(TransformSource{Dir: canonical, Files: []string{"rules/Auth.xml", "rules/pc/Auth.dev.xml"}}),
			"Target":      Equal(TransformTarget{Kind: "db", DSN: target, Driver: "sqlserver", Schema: "dbo"}),
			"OutputDir":   HaveSuffix(filepath.Join("items", "output")),
			"Phase":       Equal("post-rules"),
			"Layers":      Equal(map[string][]string{"country": {"BW", "none"}}),
			"Options":     Equal(map[string]string{"mode": "echo", "record": record}),
		}))
		Expect(sent[0].OutputDir).NotTo(BeADirectory(), "the scratch directory is removed after loading")

		Expect(bundle.Files).To(HaveLen(1))
		Expect(bundle.Files[0]).To(gstruct.MatchFields(gstruct.IgnoreExtras, gstruct.Fields{
			"Path": Equal("generated/items/Items.csv"), "Table": Equal("dbo.Items"), "Route": Equal("sources"),
		}))
		Expect(string(bundle.Files[0].contents)).To(Equal("ID,Inputs\n1,<base/>|<dev/>\n"))
	})

	It("fingerprints transformer inputs so a changed source invalidates a reviewed plan", func() {
		write(map[string]string{ConfigName: mapping("echo")})
		before, err := load(db)
		Expect(err).NotTo(HaveOccurred())
		write(map[string]string{"rules/pc/Auth.dev.xml": "<changed/>"})
		after, err := load(db)
		Expect(err).NotTo(HaveOccurred())
		Expect(after.Hash).NotTo(Equal(before.Hash))
	})

	It("offers captured transformer output before beginning the planning transaction", func() {
		write(map[string]string{ConfigName: mapping("echo")})
		cancelled := errors.New("stop at the table picker")
		ctx := tablescope.WithPicker(context.Background(), func(_ context.Context, prompt tablescope.Prompt) (tablescope.Choice, error) {
			Expect(prompt.Tables).To(Equal([]tablescope.Candidate{{Name: migrate.Name{Schema: "dbo", Name: "Items"}, Phase: "post-rules", Files: 1, Lines: 2}}))
			return tablescope.Choice{}, cancelled
		})
		_, err := Plan(ctx, nil, Options{Files: Disk(root), Schema: "dbo", Phase: "post-rules", Transform: db})
		Expect(err).To(MatchError(cancelled))
		Expect(requests()).To(HaveLen(1))
	})

	It("hands a file target to the transformer", func() {
		write(map[string]string{ConfigName: mapping("echo")})
		_, err := load(TransformTarget{Path: "/exports/acme.json"})
		Expect(err).NotTo(HaveOccurred())
		Expect(requests()[0].Target).To(Equal(TransformTarget{Kind: "file", Path: "/exports/acme.json"}))
	})

	It("skips a transformer bound to another phase, which then needs no target", func() {
		write(map[string]string{ConfigName: strings.Replace(mapping("echo"), "output: generated/items", "output: generated/items\n    phase: pre-rules", 1)})
		bundle, err := load(TransformTarget{})
		Expect(err).NotTo(HaveOccurred())
		Expect(bundle.Files).To(BeEmpty())
		Expect(record).NotTo(BeAnExistingFile())
	})

	It("lets run-time options override the declared ones", func() {
		write(map[string]string{ConfigName: mapping("echo")})
		_, err := Load(context.Background(), Options{Files: Disk(root), Schema: "dbo", Transform: db,
			TransformOptions: map[string]string{"environment": "qa", "mode": "echo"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(requests()[0].Options).To(Equal(map[string]string{"environment": "qa", "mode": "echo", "record": record}))
	})

	DescribeTable("fails loudly", func(mode string, files map[string]string, transform TransformTarget, message string) {
		write(map[string]string{ConfigName: mapping(mode)})
		write(files)
		_, err := load(transform)
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("on a non-zero exit, with stderr", "fail", nil, db, "transformer refused items"),
		Entry("on output that is not CSV", "text", nil, db, "unexpected output generated/items/notes.txt"),
		Entry("when output overlaps a source file", "echo", map[string]string{"generated/items/Items.csv": "ID\n1\n"}, db, "overlaps source file generated/items/Items.csv"),
		Entry("without a target", "echo", nil, TransformTarget{}, "transformers require a target database or file"),
	)

	It("names a command missing from PATH instead of running it through a shell", func() {
		write(map[string]string{ConfigName: strings.Replace(mapping("echo"), "command: ["+transformerBinary+"]", "command: [acme-missing-transformer]", 1)})
		_, err := load(db)
		Expect(err).To(MatchError(ContainSubstring("transformer items: command acme-missing-transformer not found on PATH")))
	})

	It("rejects transformers outside a disk root", func() {
		files := fstest.MapFS{ConfigName: {Data: []byte(mapping("echo"))}}
		_, err := Load(context.Background(), Options{Files: files, Schema: "dbo", Transform: db})
		Expect(err).To(MatchError(ContainSubstring("transformers require a CSV root on disk")))
	})

	DescribeTable("validates the declaration", func(declaration, message string) {
		files := fstest.MapFS{ConfigName: {Data: []byte("version: 1\ntransformers:\n" + declaration)}}
		_, err := Load(context.Background(), Options{Files: files, Schema: "dbo", Transform: db})
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("command", "  a: {output: out}\n", "transformer a: command is required"),
		Entry("output", "  a: {command: [x], output: ../out}\n", `transformer a: invalid output "../out"`),
		Entry("timeout", "  a: {command: [x], output: out, timeout: soon}\n", `transformer a: invalid timeout "soon"`),
		Entry("phase", "  a: {command: [x], output: out, phase: later}\n", `transformer a: invalid phase "later"`),
		Entry("overlap", "  a: {command: [x], output: out}\n  b: {command: [x], output: out/b}\n", "transformers a and b write overlapping outputs"),
	)
})
