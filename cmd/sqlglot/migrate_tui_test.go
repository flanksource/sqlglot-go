package main

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/sqlglot-go/cmd/sqlglot/internal/migrationtui"
	"github.com/flanksource/sqlglot-go/database/migrate/workflow"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Migration TUI CLI", func() {
	DescribeTable("requires a terminal before opening a migration target", func(flag string) {
		stdin := strings.NewReader("")
		root := newRootCommand(stdin)
		root.SetIn(stdin)
		root.SetOut(&bytes.Buffer{})
		root.SetArgs([]string{"migrate", "plan", flag, "--dsn", "invalid-connection"})
		Expect(root.Execute()).To(MatchError(ContainSubstring("requires a terminal")))
	}, Entry("short flag", "-i"), Entry("long flag", "--tui"))

	It("applies the reviewed bytes to the selected database after the connection file and plan file change", func() {
		dir := GinkgoT().TempDir()
		GinkgoT().Chdir(dir)
		GinkgoT().Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
		original, replacement := filepath.Join(dir, "first.db"), filepath.Join(dir, "second.db")
		first, err := sql.Open("sqlite", original)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(first.Close)
		second, err := sql.Open("sqlite", replacement)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(second.Close)
		Expect(first.Ping()).To(Succeed())
		Expect(second.Ping()).To(Succeed())
		connectionDir := filepath.Join(dir, "connections")
		Expect(os.Mkdir(connectionDir, 0700)).To(Succeed())
		connectionFile := filepath.Join(connectionDir, "inventory.yaml")
		writeConnection := func(db string) {
			yaml := "apiVersion: mission-control.flanksource.com/v1\nkind: Connection\nspec: {type: sqlite, url: {value: '" + db + "'}}\n"
			Expect(os.WriteFile(connectionFile, []byte(yaml), 0600)).To(Succeed())
		}
		writeConnection(original)
		desired := filepath.Join(dir, "desired.hcl")
		Expect(os.WriteFile(desired, []byte("schema \"main\" {}\ntable \"items\" {\n schema = schema.main\n column \"id\" { type = integer }\n}"), 0600)).To(Succeed())
		opts := MigrationOptions{TargetOptions: TargetOptions{ConnectionsDir: connectionDir}, Desired: desired}
		targets, err := migrationTargets(opts)
		Expect(err).NotTo(HaveOccurred())
		Expect(targets).To(ContainElement(HaveField("DSN", "connection://inventory")))
		path := filepath.Join(dir, "reviewed.json")
		var progress []string
		report := func(stage string) { progress = append(progress, stage) }
		plan, err := planForTerminal(GinkgoT().Context(), terminalPlanOptions{
			MigrationOptions: opts, target: migrationtui.Target{DSN: "connection://inventory"}, path: path, run: "terminal-plan", progress: report,
		})
		Expect(err).NotTo(HaveOccurred())
		root, err := os.OpenRoot(dir)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(root.Close)
		saved, err := root.ReadFile("reviewed.json")
		Expect(err).NotTo(HaveOccurred())
		Expect(saved).To(Equal([]byte(plan.Result.Original)))
		writeConnection(replacement)
		Expect(os.WriteFile(path, []byte("{}"), 0600)).To(Succeed())
		result, err := plan.Apply(GinkgoT().Context(), nil, report)
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(BeAssignableToTypeOf(workflow.ApplyResult{}))
		unit := plan.Result.Units[0].ID
		Expect(progress).To(ContainElements("Inspecting target schema", "Applying schema unit "+unit+" (0/1)", "Completed schema unit "+unit+" (1/1)"))
		var originalCount, replacementCount int
		const query = "SELECT count(*) FROM sqlite_schema WHERE name = 'items'"
		Expect(first.QueryRow(query).Scan(&originalCount)).To(Succeed())
		Expect(second.QueryRow(query).Scan(&replacementCount)).To(Succeed())
		Expect([]int{originalCount, replacementCount}).To(Equal([]int{1, 0}))
	})
})
