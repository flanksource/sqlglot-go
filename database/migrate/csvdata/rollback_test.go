package csvdata

import (
	"context"
	"testing/fstest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CSV rollback options", func() {
	It("validates the rollback scope in the mapping", func() {
		files := fstest.MapFS{ConfigName: {Data: []byte("version: 1\nrollbackOptions: {scope: session}\n")}}
		_, err := Load(context.Background(), Options{Files: files, Schema: "dbo"})
		Expect(err).To(MatchError(ContainSubstring("rollbackOptions.scope must be phase or table")))
	})

	It("includes a configured rollback scope in the review fingerprint", func() {
		artifact := Artifact{Kind: ArtifactKind, Version: 1, RollbackOptions: &RollbackOptions{Scope: "table"}}
		artifact.Hash = artifact.fingerprint()
		Expect(artifact.Validate(artifact.Hash, nil)).To(Succeed())
		artifact.RollbackOptions.Scope = "phase"
		Expect(artifact.Validate(artifact.Hash, nil)).To(MatchError(ContainSubstring("reviewed CSV hash")))
	})

	DescribeTable("orders whole tables by their foreign keys", func(parent, child TablePlan, expected []string) {
		link := relationship{Parent: parent.Table, Child: child.Table}
		works := []tableWork{
			{meta: metadata{Name: parent.Table, Relations: []relationship{link}}, plan: parent},
			{meta: metadata{Name: child.Table, Relations: []relationship{link}}, plan: child},
		}
		order, err := tableApplyOrder(works)
		if expected == nil {
			Expect(err).To(MatchError(ContainSubstring("use rollbackOptions.scope: phase")))
			return
		}
		Expect(err).NotTo(HaveOccurred())
		names := make([]string, len(order))
		for i, work := range order {
			names[i] = work.meta.Name
		}
		Expect(names).To(Equal(expected))
	},
		Entry("write parents first", TablePlan{Table: "dbo.Parent", Inserts: 1}, TablePlan{Table: "dbo.Child", Inserts: 1}, []string{"dbo.Parent", "dbo.Child"}),
		Entry("delete children first", TablePlan{Table: "dbo.Parent", SnapshotDeletes: 1}, TablePlan{Table: "dbo.Child", ExplicitDeletes: 1}, []string{"dbo.Child", "dbo.Parent"}),
		Entry("move children before deleting a parent", TablePlan{Table: "dbo.AParent", ExplicitDeletes: 1}, TablePlan{Table: "dbo.ZChild", Updates: 1}, []string{"dbo.ZChild", "dbo.AParent"}),
		Entry("requires phase rollback for interleaved writes and deletes", TablePlan{Table: "dbo.Parent", Inserts: 1, SnapshotDeletes: 1}, TablePlan{Table: "dbo.Child", Inserts: 1, SnapshotDeletes: 1}, nil),
	)
})

var _ = Describe("CSV snapshot selection", func() {
	const base = "labels.csv"
	var declared = []string{base}
	var baseline = File{Path: base, Table: "dbo.Labels"}
	var overlay = File{Path: "labels.MW.csv", Table: baseline.Table, Tags: map[string]string{"country": "MW"}}
	var unexpected = File{Path: "extra.csv", Table: baseline.Table}

	DescribeTable("requires the complete base for omission deletes", func(policy string, files []File, expectSnapshot, expectError bool) {
		selected, err := snapshotSelected(files, declared, policy)
		if expectError {
			Expect(err).To(MatchError(ContainSubstring("exactly the declared base files")))
		} else {
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(selected).To(Equal(expectSnapshot))
	},
		Entry("optional base with an overlay", "snapshot-if-base", []File{baseline, overlay}, true, false),
		Entry("optional overlay alone", "snapshot-if-base", []File{overlay}, false, false),
		Entry("optional base with an unexpected file", "snapshot-if-base", []File{baseline, unexpected}, false, true),
		Entry("strict overlay alone", "snapshot", []File{overlay}, false, true),
		Entry("explicit regardless of input", "explicit", []File{baseline, overlay}, false, false),
	)
})
