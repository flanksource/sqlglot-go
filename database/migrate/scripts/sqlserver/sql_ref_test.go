package sqlserver

import (
	"context"
	"encoding/json"
	"io/fs"
	"strings"
	"testing/fstest"

	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SQL file references", func() {
	const path = "scripts/setup/body.sql"
	const body = "SELECT 'reference-only';\r\n"
	var plan PlanFile
	BeforeEach(func() {
		s := scripts.Script{ID: "setup", SQL: body, SQLRef: &scripts.SQLRef{Path: path, SHA256: scripts.SourceHash(body)}}
		file, err := (PlanFile{Kind: PlanFileKind, Version: PlanFileVersion, Bundle: PlanBundle{Scripts: []scripts.Script{s}},
			Actions: []scripts.Pending{{Script: s}}}).seal()
		Expect(err).NotTo(HaveOccurred())
		data, err := json.Marshal(file)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring("reference-only"))
		Expect(json.Unmarshal(data, &plan)).To(Succeed())
		Expect(plan.Verify()).To(Succeed())
	})
	It("loads the exact verified bytes once for planning and execution without changing the reviewed file", func() {
		resolved, err := plan.resolveSQL(fstest.MapFS{path: {Data: []byte(body)}})
		Expect(err).NotTo(HaveOccurred())
		Expect(resolved.Actions[0].Script.SQL).To(Equal(body))
		Expect(resolved.Bundle.Scripts[0].SQL).To(Equal(body))
		Expect(plan.Bundle.Scripts[0].SQL).To(BeEmpty())
		Expect(plan.Verify()).To(Succeed())
	})
	It("refuses an edited action even when its script ID is unchanged", func() {
		plan.Actions[0].Script.Name = "other"
		Expect(plan.Verify()).To(MatchError(And(ContainSubstring("integrity check failed"), ContainSubstring("differs from its bundle"))))
		_, err := json.Marshal(plan)
		Expect(err).To(MatchError(ContainSubstring("differs from its bundle")))
	})

	It("reads version 5 shared scripts, queries and answers exactly", func() {
		plan.Version = 5
		answer := &scripts.ReadAnswer{Digest: "reviewed-answer", Rows: 1}
		read := scripts.PlannedRead{Read: scripts.Read{SQL: "SELECT shared_input"}, Answer: answer, Recorded: answer}
		plan.Actions[0].Reads = []scripts.PlannedRead{read, {Read: read.Read, Answer: answer, Changed: true}}
		var err error
		plan.Hash, err = plan.digest()
		Expect(err).NotTo(HaveOccurred())
		data, err := json.Marshal(plan)
		Expect(err).NotTo(HaveOccurred())
		for _, value := range []string{path, read.SQL, answer.Digest} {
			Expect(strings.Count(string(data), value)).To(Equal(1), value)
		}
		var restored PlanFile
		Expect(json.Unmarshal(data, &restored)).To(Succeed())
		Expect(restored).To(Equal(plan))
		Expect(restored.Verify()).To(Succeed())
		Expect(json.Unmarshal([]byte(strings.Replace(string(data), `"query":1`, `"query":9`, 1)), &restored)).To(MatchError(ContainSubstring("query")))
	})

	It("keeps fingerprints and changed answers without storing the full ledger or query text", func() {
		original := &scripts.ReadAnswer{Digest: "previous", Rows: 1}
		current := &scripts.ReadAnswer{Digest: "current", Rows: 2}
		plan.Ledger = map[string]scripts.State{"setup": {Hash: "reviewed", Outcome: "applied", Reads: map[string]scripts.ReadAnswer{"historical": *original}}, "outside": {Hash: "prior"}}
		plan.Actions[0].Reads = []scripts.PlannedRead{
			{Read: scripts.Read{SQL: "SELECT unchanged"}, Recorded: original, Answer: original},
			{Read: scripts.Read{SQL: "SELECT changed"}, Recorded: original, Answer: current, Changed: true},
		}
		var err error
		plan.Hash, err = plan.digest()
		Expect(err).NotTo(HaveOccurred())
		data, err := json.Marshal(plan)
		Expect(err).NotTo(HaveOccurred())
		for _, value := range []string{"historical", "outside", "SELECT", "policyHash", "sourceHash"} {
			Expect(string(data)).NotTo(ContainSubstring(value))
		}
		var restored PlanFile
		Expect(json.Unmarshal(data, &restored)).To(Succeed())
		Expect(restored.Verify()).To(Succeed())
		Expect(restored.Actions[0].Reads).To(HaveLen(1))
		Expect(restored.Actions[0].Reads[0].Answer).To(Equal(current))
		Expect(restored.moved(plan)).To(BeEmpty())
		plan.Ledger["outside"] = scripts.State{Hash: "moved"}
		Expect(restored.moved(plan)).NotTo(BeEmpty())
	})

	DescribeTable("fails before opening a database even for an unselected script", func(files fs.FS, message string) {
		_, err := Apply(context.Background(), nil, plan, WithSQLFiles(files))
		Expect(err).To(MatchError(And(ContainSubstring(path), ContainSubstring(message))))
	},
		Entry("modified SQL", fstest.MapFS{path: {Data: []byte("SELECT 2")}}, "SHA-256"),
		Entry("missing SQL", fstest.MapFS{}, "not exist"),
		Entry("absent source root", nil, "source"),
	)
})
