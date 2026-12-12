package csvdata

import (
	"context"
	"encoding/json"

	"github.com/flanksource/sqlglot-go/internal/tablescope"
	"github.com/flanksource/sqlglot-go/migrate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CSV table selection", func() {
	It("retains all selected source files and keeps the full input fingerprint", func() {
		settings := Settings{Phase: "pre-rules"}
		files := []File{
			{Table: "dbo.Items", Path: "Items.csv", settings: settings, sourceLines: 12},
			{Table: "dbo.Items", Path: "Items_BW.csv", settings: settings, sourceLines: 7},
			{Table: "dbo.Orders", Path: "Orders.csv", settings: Settings{Phase: "post-rules"}},
		}
		input := Bundle{Files: files, Hash: "captured-source"}
		name := migrate.Name{Schema: "dbo", Name: "Items"}
		var prompt tablescope.Prompt
		ctx := tablescope.WithPicker(context.Background(), func(_ context.Context, p tablescope.Prompt) (tablescope.Choice, error) {
			prompt = p
			return tablescope.Choice{Tables: []migrate.Name{name}}, nil
		})
		scoped, err := pickTables(ctx, input, "pre-rules")
		Expect(err).NotTo(HaveOccurred())
		Expect(prompt.Tables).To(Equal([]tablescope.Candidate{{Name: name, Phase: "pre-rules", Files: 2, Lines: 19}}))
		Expect(scoped).To(Equal(Bundle{Files: files[:2], Hash: input.Hash, selectedTables: []string{"dbo.Items"}}))
		Expect(input.Files).To(HaveLen(3))
	})

	DescribeTable("validates a saved CSV plan across artifact round trips", func(selected []string) {
		artifact := Artifact{Kind: ArtifactKind, Version: 1, SelectedTables: selected,
			Files: []File{{Table: "dbo.items", Path: "Items.csv"}}, Tables: []TablePlan{{Table: "dbo.Items", Phase: "pre-rules"}}}
		artifact.Hash = artifact.fingerprint()
		body, err := json.Marshal(artifact)
		Expect(err).NotTo(HaveOccurred())
		var restored Artifact
		Expect(json.Unmarshal(body, &restored)).To(Succeed())
		Expect(restored.Validate(artifact.Hash, nil)).To(Succeed())
		restored.SelectedTables = []string{"dbo.Orders"}
		Expect(restored.Validate(artifact.Hash, nil)).To(MatchError(ContainSubstring("hash")))
	},
		Entry("full legacy scope", []string(nil)),
		Entry("explicit route scope", []string{"dbo.items"}),
	)
})
