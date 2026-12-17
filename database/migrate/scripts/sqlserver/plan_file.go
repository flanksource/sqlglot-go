package sqlserver

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

const (
	// PlanFileKind identifies a plan file among migration artifacts.
	PlanFileKind = "sqlglot-go/script-plan"
	// Version 6 stores execution decisions and fingerprints separately from review data.
	PlanFileVersion = 6
	// planFileScriptsVersion is the last format whose schema step was a list of
	// statements; a file of it without a schema step still reads.
	planFileScriptsVersion = 2
)

// PlanTarget is the database a plan was made for.
type PlanTarget struct {
	Server   string `json:"server"`
	Database string `json:"database"`
	Scope    string `json:"scope"`
}

func (t PlanTarget) String() string { return t.Server + "/" + t.Database + "/" + t.Scope }

// PlanBundle holds prepared scripts with SQL or verified file references,
// their effects, the registered functions
// and the declared-schema step, a reviewed engine artifact.
type PlanBundle struct {
	RetryUncertain bool             `json:"retryUncertain,omitempty"`
	Scripts        []scripts.Script `json:"scripts"`
	Functions      []Function       `json:"functions,omitempty"`
	Schema         *engine.Artifact `json:"schema,omitempty"`
	Stage          *scripts.Stage   `json:"stage,omitempty"`
	History        *HistoryImport   `json:"history,omitempty"`
}

// PlanFile describes what the target looked
// like (its ledger and every observed input) and the ordered actions apply
// takes. Hash covers every other field; it guards the file's integrity and
// nothing else.
type PlanFile struct {
	Kind    string                   `json:"kind"`
	Version int                      `json:"version"`
	Target  PlanTarget               `json:"target"`
	Bundle  PlanBundle               `json:"bundle"`
	Ledger  map[string]scripts.State `json:"ledger"`
	// Absorbed are the other ledger scopes the plan read, newest row per path
	// with Target.Scope, and apply moves into it.
	Absorbed        []string          `json:"absorbed,omitempty"`
	Observations    map[string]string `json:"observations"`
	Actions         []scripts.Pending `json:"actions"`
	Warnings        []string          `json:"warnings,omitempty"`
	Hash            string            `json:"hash"`
	otherLedgerHash string
	readHashes      map[string]string
}

// StalePlanError refuses a plan whose target moved since it was made.
type StalePlanError struct {
	Moved []string `json:"moved"`
}

func (e *StalePlanError) Error() string {
	return "plan is stale: " + strings.Join(e.Moved, "; ") + "; run sqlglot migrate plan again"
}

// UnmarshalJSON reads a plan file strictly. A version 2 file that carries a
// schema step is refused by name: its statements are not a v3 artifact, and
// decoding it as one would silently drop them.
func (p *PlanFile) UnmarshalJSON(data []byte) error {
	var head struct {
		Version int `json:"version"`
		Bundle  struct {
			Schema json.RawMessage `json:"schema"`
		} `json:"bundle"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	if head.Version == planFileScriptsVersion && len(head.Bundle.Schema) > 0 && !bytes.Equal(head.Bundle.Schema, []byte("null")) {
		return errLegacySchemaStep
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if head.Version == 6 {
		return p.decodeExecution(decoder)
	}
	if head.Version == 5 {
		return p.decodeIndexed(decoder)
	}
	return decoder.Decode((*plainPlan)(p))
}

var errLegacySchemaStep = fmt.Errorf("plan file version %d carries a schema step of statements: it was made by an older version and must be re-planned (run sqlglot migrate plan again)", planFileScriptsVersion)

func (p PlanFile) digest() (string, error) {
	p.Hash = ""
	encoded, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return scripts.SourceHash(string(encoded)), nil
}

// seal sets the integrity hash.
func (p PlanFile) seal() (PlanFile, error) {
	if err := p.compactSQL(); err != nil {
		return PlanFile{}, err
	}
	hash, err := p.digest()
	p.Hash = hash
	return p, err
}

// Verify checks the file's kind, version and integrity hash.
func (p PlanFile) Verify() error {
	if p.Kind == PlanFileKind && p.Version == 1 {
		return fmt.Errorf("plan file version 1 predates absorbed ledger scopes; re-run sqlglot migrate plan")
	}
	if p.Kind != PlanFileKind || p.Version < planFileScriptsVersion || p.Version > PlanFileVersion {
		return fmt.Errorf("not a version 2, 3, 4, 5 or 6 %s file (kind %q, version %d)", PlanFileKind, p.Kind, p.Version)
	}
	if p.Version == planFileScriptsVersion && p.Bundle.Schema != nil {
		return errLegacySchemaStep
	}
	hash, err := p.digest()
	if err != nil {
		return fmt.Errorf("plan file integrity check failed: %w", err)
	}
	if p.Hash == "" || hash != p.Hash {
		return fmt.Errorf("plan file integrity check failed: hash %q does not match its content", p.Hash)
	}
	return p.validateRefs()
}

func (p PlanFile) ValidateAcknowledgements(acks []string) error {
	if p.Bundle.Stage == nil {
		return nil
	}
	if p.Bundle.Schema != nil {
		return engine.ValidateAcknowledgements(*p.Bundle.Schema, acks)
	}
	if len(acks) != 0 {
		return fmt.Errorf("this deployment phase has no schema changes to acknowledge")
	}
	return nil
}

// Functions are the functions and built-ins the plan selects scripts by.
func (p PlanFile) Functions() []scripts.FunctionInput {
	return scripts.FunctionInputs(p.Actions, p.Ledger)
}

// action is the planned action of the script id; every script of the bundle
// has one.
func (p PlanFile) action(id string) scripts.Pending {
	return p.Actions[slices.IndexFunc(p.Actions, func(item scripts.Pending) bool { return item.Script.ID == id })]
}

// moved lists what differs between p and fresh, a plan of the same bundle
// made now: the ledger, the observations and the actions they select.
func (p PlanFile) moved(fresh PlanFile) []string {
	sources := make(map[string]string, len(p.Actions))
	for _, action := range p.Actions {
		sources[action.Script.ID] = action.Script.SourceName()
	}
	var out []string
	if p.otherLedgerHash != "" {
		var other string
		fresh.Ledger, other = fresh.splitLedger()
		if other != p.otherLedgerHash {
			out = append(out, "ledger rows outside the bundle changed")
		}
	}
	for _, id := range unionKeys(p.Ledger, fresh.Ledger) {
		if before, after := p.Ledger[id], fresh.Ledger[id]; before.Hash != after.Hash || before.Outcome != after.Outcome {
			out = append(out, "ledger row "+cmp.Or(sources[id], id)+" changed")
		}
	}
	for _, key := range unionKeys(p.Observations, fresh.Observations) {
		if p.Observations[key] != fresh.Observations[key] {
			out = append(out, "observed input "+key+" changed")
		}
	}
	if len(p.Actions) != len(fresh.Actions) {
		return append(out, fmt.Sprintf("the bundle plans %d actions, the file %d", len(fresh.Actions), len(p.Actions)))
	}
	for i, before := range p.Actions {
		after := fresh.Actions[i]
		if change := actionChange(before, after); change != "" {
			out = append(out, change)
		} else if p.Version == 6 && p.readHash(before) != fresh.readHash(after) ||
			p.Version < 6 && !slices.EqualFunc(before.Reads, after.Reads, func(a, b scripts.PlannedRead) bool { return a.SQL == b.SQL }) {
			out = append(out, "action "+before.Script.SourceName()+" reads changed")
		}
	}
	return out
}

func actionChange(before, after scripts.Pending) string {
	source := "action " + before.Script.SourceName()
	switch {
	case before.Script.ID != after.Script.ID:
		return source + " is now " + after.Script.SourceName()
	case before.Selected != after.Selected || before.Script.NoStatements != after.Script.NoStatements || !slices.Equal(before.Reasons, after.Reasons):
		return source + " now " + describeSelection(after)
	case !slices.Equal(before.Blocked, after.Blocked):
		return source + " blocked by " + strings.Join(after.Blocked, ", ")
	case before.State.Hash != after.State.Hash:
		return source + " source, policy or inputs changed"
	case before.State.EffectsHash != after.State.EffectsHash || !slices.Equal(before.EffectsUnknown, after.EffectsUnknown):
		return source + " effects changed"
	}
	return ""
}

func describeSelection(item scripts.Pending) string {
	if !item.Selected {
		return "skipped"
	}
	return "runs for " + strings.Join(item.Reasons, ", ")
}

func unionKeys[V any](a, b map[string]V) []string {
	keys := slices.Collect(maps.Keys(a))
	for key := range b {
		if _, ok := a[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// Selected lists the scripts the plan runs, in order.
func (p PlanFile) Selected() []string {
	var out []string
	for _, item := range p.Actions {
		if item.Selected {
			out = append(out, item.Script.ID)
		}
	}
	return out
}

// Changed reports whether applying the plan changes anything beyond running
// its `runs: always` scripts.
func (p PlanFile) Changed() bool {
	if p.Bundle.Schema != nil && len(p.Bundle.Schema.Units) > 0 {
		return true
	}
	for _, item := range p.Actions {
		if item.Selected && !slices.Equal(item.Reasons, []string{"always"}) {
			return true
		}
	}
	return false
}
