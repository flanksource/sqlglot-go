package sqlserver

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
)

// The in-memory plan retains the complete review. Only decisions, their
// inputs and the evidence needed to check them cross the apply boundary.
type executionPlan struct {
	plainPlan
	Ledger          map[string]ledgerCheck `json:"ledger"`
	OtherLedgerHash string                 `json:"otherLedgerHash,omitempty"`
	Actions         []executionAction      `json:"actions"`
}

type ledgerCheck struct {
	Hash    string             `json:"hash"`
	Outcome string             `json:"outcome"`
	Inputs  map[string]string  `json:"inputs,omitempty"`
	Values  map[string]*string `json:"values,omitempty"`
}

type actionCheck struct {
	Hash        string             `json:"hash"`
	EffectsHash string             `json:"effectsHash,omitempty"`
	Inputs      map[string]string  `json:"inputs,omitempty"`
	Values      map[string]*string `json:"values,omitempty"`
}

type executionAction struct {
	scripts.Pending
	ScriptID string        `json:"script"`
	State    actionCheck   `json:"state"`
	ReadHash string        `json:"readHash,omitempty"`
	Reads    []changedRead `json:"reads,omitempty"`
}

type changedRead struct {
	Key      string               `json:"key"`
	Objects  []scripts.ObjectName `json:"objects,omitempty"`
	Recorded *scripts.ReadAnswer  `json:"recorded"`
	Answer   *scripts.ReadAnswer  `json:"answer"`
}

func (p PlanFile) splitLedger() (map[string]scripts.State, string) {
	if p.otherLedgerHash != "" || len(p.Ledger) == 0 {
		return p.Ledger, p.otherLedgerHash
	}
	current := make(map[string]scripts.State)
	for _, script := range p.Bundle.Scripts {
		if state, ok := p.Ledger[script.ID]; ok {
			current[script.ID] = state
		}
	}
	if len(current) == len(p.Ledger) {
		return current, ""
	}
	other := make(map[string]string)
	for id, state := range p.Ledger {
		if _, ok := current[id]; !ok {
			other[id] = scripts.Digest(state.Hash, state.Outcome)
		}
	}
	return current, scripts.InputHash(other)
}

func (p PlanFile) readHash(item scripts.Pending) string {
	if hash, ok := p.readHashes[item.Script.ID]; ok {
		return hash
	}
	if len(item.Reads) == 0 {
		return ""
	}
	fields := make([]string, 0, 3*len(item.Reads))
	for _, read := range item.Reads {
		fields = append(fields, read.SQL)
		for _, answer := range []*scripts.ReadAnswer{read.Recorded, read.Answer} {
			if answer == nil {
				fields = append(fields, "")
			} else {
				fields = append(fields, answerKey(*answer))
			}
		}
	}
	return scripts.Digest(fields...)
}

func (p PlanFile) encodeExecution() ([]byte, error) {
	index, err := p.scriptIndex()
	if err != nil {
		return nil, err
	}
	wire := executionPlan{plainPlan: plainPlan(p)}
	wire.Bundle.Scripts = slices.Clone(p.Bundle.Scripts)
	for i := range wire.Bundle.Scripts {
		s := &wire.Bundle.Scripts[i]
		s.ContextPolicy, s.Effects, s.Defines = "", nil, nil
	}
	ledger, rest := p.splitLedger()
	wire.OtherLedgerHash = rest
	if ledger != nil {
		wire.Ledger = make(map[string]ledgerCheck, len(ledger))
	}
	for id, state := range ledger {
		wire.Ledger[id] = ledgerCheck{Hash: state.Hash, Outcome: state.Outcome, Inputs: state.Inputs, Values: state.Values}
	}
	if p.Actions != nil {
		wire.Actions = make([]executionAction, 0, len(p.Actions))
	}
	for _, action := range p.Actions {
		id := action.Script.ID
		if s, ok := index[id]; !ok || !reflect.DeepEqual(s, action.Script) {
			return nil, fmt.Errorf("action script %q differs from its bundle", id)
		}
		state := action.State
		item := executionAction{Pending: action, ScriptID: id, ReadHash: p.readHash(action),
			State: actionCheck{Hash: state.Hash, EffectsHash: state.EffectsHash, Inputs: state.Inputs, Values: state.Values}}
		for _, r := range action.Reads {
			if !r.Changed {
				continue
			}
			key := r.QueryKey
			if key == "" {
				key = r.Key()
			}
			item.Reads = append(item.Reads, changedRead{Key: key, Objects: r.Objects, Recorded: r.Recorded, Answer: r.Answer})
		}
		wire.Actions = append(wire.Actions, item)
	}
	return json.Marshal(wire)
}

func (p *PlanFile) decodeExecution(decoder *json.Decoder) error {
	var wire executionPlan
	if err := decoder.Decode(&wire); err != nil {
		return err
	}
	file := PlanFile(wire.plainPlan)
	index, err := file.scriptIndex()
	if err != nil {
		return err
	}
	for _, s := range index {
		if s.Effects != nil || s.Defines != nil || s.ContextPolicy != "" {
			return fmt.Errorf("execution plan contains derived analysis for %q", s.ID)
		}
	}
	file.otherLedgerHash = wire.OtherLedgerHash
	if wire.Ledger != nil {
		file.Ledger = make(map[string]scripts.State, len(wire.Ledger))
	}
	for id, row := range wire.Ledger {
		if _, ok := index[id]; !ok {
			return fmt.Errorf("ledger references unknown script %q", id)
		}
		file.Ledger[id] = scripts.State{Hash: row.Hash, Outcome: row.Outcome, Inputs: row.Inputs, Values: row.Values}
	}
	if wire.Actions != nil {
		file.Actions = make([]scripts.Pending, 0, len(wire.Actions))
	}
	for _, item := range wire.Actions {
		s, ok := index[item.ScriptID]
		if !ok {
			return fmt.Errorf("action references unknown script %q", item.ScriptID)
		}
		delete(index, item.ScriptID)
		if item.ReadHash != "" {
			if file.readHashes == nil {
				file.readHashes = make(map[string]string)
			}
			file.readHashes[s.ID] = item.ReadHash
		}
		action := item.Pending
		action.Script = s
		action.State = scripts.State{Hash: item.State.Hash, EffectsHash: item.State.EffectsHash, Inputs: item.State.Inputs, Values: item.State.Values}
		for _, r := range item.Reads {
			if item.ReadHash == "" || r.Key == "" || r.Recorded == nil || r.Answer == nil {
				return fmt.Errorf("incomplete changed read for %q", s.ID)
			}
			action.Reads = append(action.Reads, scripts.PlannedRead{Read: scripts.Read{Objects: r.Objects}, QueryKey: r.Key,
				Recorded: r.Recorded, Answer: r.Answer, Changed: true})
		}
		file.Actions = append(file.Actions, action)
	}
	*p = file
	return nil
}
