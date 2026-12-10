package csvdata

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Interactive CSV row previews", func() {
	It("captures only changed values and limits each action outside the saved plan", func() {
		work := tableWork{
			meta: metadata{Name: "dbo.Items", Columns: []column{{Name: "ID", Type: "int"}, {Name: "Label", Type: "nvarchar"}}},
			key:  []string{"ID"}, fields: []string{"ID", "Label"}, previewLimit: 1,
			rows: []inputRow{
				{source: "Items.csv record 2", values: map[string]any{"ID": 1, "Label": "new label"}},
				{source: "Items.csv record 3", values: map[string]any{"ID": 2, "Label": "other change"}},
				{source: "Items.csv record 4", values: map[string]any{"ID": 3}, delete: true},
			},
		}
		var observed, deleted []string
		states := []rowState{
			{record: 1, found: true, existing: map[string]any{"ID": 1, "Label": "original label"}, desired: map[string]any{"ID": 1, "Label": "new label"}},
			{record: 2, found: true, existing: map[string]any{"ID": 2, "Label": "old value"}, desired: map[string]any{"ID": 2, "Label": "other change"}},
			{record: 3, found: true, existing: map[string]any{"ID": 3, "Label": "removed"}},
		}
		for _, state := range states {
			Expect(work.recordGroup([]rowState{state}, &observed, &deleted)).To(Succeed())
		}
		Expect(work.previews).To(Equal([]RowPreview{
			{Action: "update", Key: "ID=1", Source: "Items.csv record 2", Fields: []FieldPreview{{Column: "Label", Before: `"original label"`, After: `"new label"`}}},
			{Action: "delete", Key: "ID=3", Source: "Items.csv record 4", Fields: []FieldPreview{{Column: "ID", Before: "3"}, {Column: "Label", Before: `"removed"`}}},
		}))
		artifact := Artifact{Tables: []TablePlan{work.plan}}
		baseHash := artifact.fingerprint()
		artifact.RowPreviews = map[string][]RowPreview{"dbo.Items": work.previews}
		body, err := json.Marshal(artifact)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).NotTo(ContainSubstring("original label"))
		Expect(artifact.fingerprint()).To(Equal(baseHash))
	})
})
