package csvsource

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/flanksource/sqlglot-go/database/migrate/csvdata"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gstruct"
)

func TestDirectory(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Git-aware CSV sources")
}

var _ = Describe("CSV sources from a Git checkout", func() {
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

		bundle, err := csvdata.Load(context.Background(), csvdata.Options{Files: Directory(root), Schema: "dbo"})
		Expect(err).NotTo(HaveOccurred())
		Expect(bundle.Files).To(HaveLen(2))
		Expect(bundle.Files[0]).To(gstruct.MatchFields(gstruct.IgnoreExtras, gstruct.Fields{
			"Path": Equal("items.csv"), "Table": Equal("dbo.Items"), "Route": Equal("sidecar"),
		}))
		Expect(bundle.Files[1].Path).To(Equal("mapped.csv"))
		Expect(bundle.Unmatched).To(Equal([]string{"ignored.csv"}))
	})

	It("is a disk root exec transformers can run in", func() {
		disk, ok := Directory(root).(csvdata.DiskFS)
		Expect(ok).To(BeTrue())
		Expect(disk.Dir()).To(Equal(root.Name()))
	})

	It("rejects CSV and mapping links outside the checkout", func() {
		outside := filepath.Join(GinkgoT().TempDir(), "outside")
		Expect(os.WriteFile(outside, []byte("ID\n1\n"), 0o600)).To(Succeed())
		Expect(root.Symlink(outside, "items.csv")).To(Succeed())
		Expect(root.Symlink(outside, "items.csv.yaml")).To(Succeed())

		_, err := csvdata.Load(context.Background(), csvdata.Options{Files: Directory(root), Schema: "dbo"})
		Expect(err).To(MatchError(ContainSubstring("items.csv.yaml resolves outside")))
		Expect(root.Remove("items.csv.yaml")).To(Succeed())
		_, err = csvdata.Load(context.Background(), csvdata.Options{Files: Directory(root), Schema: "dbo"})
		Expect(err).To(MatchError(ContainSubstring("items.csv resolves outside")))
	})
})
