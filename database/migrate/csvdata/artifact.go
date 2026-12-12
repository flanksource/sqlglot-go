package csvdata

import (
	"fmt"
	"slices"
)

const ArtifactKind = "csv-data"

type Artifact struct {
	Kind            string                  `json:"kind"`
	Version         int                     `json:"version"`
	Schema          string                  `json:"schema"`
	Database        string                  `json:"database"`
	Target          string                  `json:"target"`
	Source          string                  `json:"source"`
	Phase           string                  `json:"phase,omitempty"`
	SelectedTables  []string                `json:"selectedTables,omitempty"`
	Files           []File                  `json:"files"`
	Unmatched       []string                `json:"unmatched,omitempty"`
	Filters         map[string][]string     `json:"filters"`
	Tables          []TablePlan             `json:"tables"`
	Hash            string                  `json:"hash"`
	RollbackOptions *RollbackOptions        `json:"rollbackOptions,omitempty"`
	RowPreviews     map[string][]RowPreview `json:"-"`
}

type RollbackOptions struct {
	Scope string `json:"scope" yaml:"scope"`
}

func (o *RollbackOptions) validate() error {
	if o != nil && o.Scope != "phase" && o.Scope != "table" {
		return fmt.Errorf("rollbackOptions.scope must be phase or table, got %q", o.Scope)
	}
	return nil
}

type TablePlan struct {
	Table           string `json:"table"`
	Phase           string `json:"phase"`
	Inserts         int    `json:"inserts"`
	Updates         int    `json:"updates"`
	ExplicitDeletes int    `json:"explicitDeletes"`
	SnapshotDeletes int    `json:"snapshotDeletes"`
	Unchanged       int    `json:"unchanged"`
	SchemaHash      string `json:"schemaHash"`
	StateHash       string `json:"stateHash"`
	DeleteHash      string `json:"deleteHash,omitempty"`
}

func (a Artifact) tableRollback() bool {
	return a.RollbackOptions != nil && a.RollbackOptions.Scope == "table"
}

func (a Artifact) tablesForPhase(phase string) []TablePlan {
	var tables []TablePlan
	for _, table := range a.Tables {
		if table.Phase == phase {
			tables = append(tables, table)
		}
	}
	return tables
}

func (a Artifact) Acknowledgements() []string {
	result := []string{}
	for _, table := range a.Tables {
		if ack := table.Acknowledgement(); ack != "" {
			result = append(result, ack)
		}
	}
	slices.Sort(result)
	return result
}

// Acknowledgement is the reviewed acknowledgement ID for deleting rows from this table.
func (t TablePlan) Acknowledgement() string {
	count := t.ExplicitDeletes + t.SnapshotDeletes
	if count == 0 {
		return ""
	}
	return fmt.Sprintf("csv-delete:%s:%d:%s", t.Table, count, t.DeleteHash)
}

func (a Artifact) fingerprint() string {
	a.Hash = ""
	return jsonDigest(a)
}

func (a Artifact) Validate(hash string, acknowledgements []string) error {
	if err := a.RollbackOptions.validate(); err != nil {
		return err
	}
	if a.Kind != ArtifactKind || a.Version != 1 || a.Hash == "" || a.Hash != hash || a.Hash != a.fingerprint() {
		return fmt.Errorf("reviewed CSV hash does not match artifact")
	}
	if err := a.validateTables(); err != nil {
		return err
	}
	provided := slices.Clone(acknowledgements)
	slices.Sort(provided)
	if !slices.Equal(a.Acknowledgements(), provided) {
		return fmt.Errorf("CSV apply requires the exact reviewed delete acknowledgements")
	}
	return nil
}
