package sqlserver

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
)

type plainPlan PlanFile

type indexedPlan struct {
	plainPlan
	Actions []indexedAction      `json:"actions"`
	Queries []string             `json:"queries,omitempty"`
	Answers []scripts.ReadAnswer `json:"answers,omitempty"`
}

type indexedAction struct {
	scripts.Pending
	ScriptID string        `json:"script"`
	Reads    []indexedRead `json:"reads,omitempty"`
}

// Indexes start at one. Zero represents an absent answer.
type indexedRead struct {
	Query    int                  `json:"query"`
	Objects  []scripts.ObjectName `json:"objects"`
	Recorded int                  `json:"recorded,omitempty"`
	Answer   int                  `json:"answer,omitempty"`
	Changed  bool                 `json:"changed,omitempty"`
}

func (p PlanFile) scriptIndex() (map[string]scripts.Script, error) {
	index := make(map[string]scripts.Script, len(p.Bundle.Scripts))
	for _, s := range p.Bundle.Scripts {
		if _, ok := index[s.ID]; ok || s.ID == "" {
			return nil, fmt.Errorf("duplicate or empty script ID %q in plan", s.ID)
		}
		index[s.ID] = s
	}
	return index, nil
}

func (p PlanFile) MarshalJSON() ([]byte, error) {
	if p.Version == 6 {
		return p.encodeExecution()
	}
	if p.Version != 5 {
		return json.Marshal(plainPlan(p))
	}
	index, err := p.scriptIndex()
	if err != nil {
		return nil, err
	}
	out := indexedPlan{plainPlan: plainPlan(p)}
	if p.Actions != nil {
		out.Actions = make([]indexedAction, 0, len(p.Actions))
	}
	queries := make(map[string]int)
	answers := make(map[string]int)
	answerID := func(a *scripts.ReadAnswer) int {
		if a == nil {
			return 0
		}
		key := answerKey(*a)
		if answers[key] == 0 {
			out.Answers = append(out.Answers, *a)
			answers[key] = len(out.Answers)
		}
		return answers[key]
	}
	for _, action := range p.Actions {
		id := action.Script.ID
		if s, ok := index[id]; !ok || !reflect.DeepEqual(s, action.Script) {
			return nil, fmt.Errorf("action script %q differs from its bundle", id)
		}
		item := indexedAction{Pending: action, ScriptID: id}
		for _, r := range action.Reads {
			if queries[r.SQL] == 0 {
				out.Queries = append(out.Queries, r.SQL)
				queries[r.SQL] = len(out.Queries)
			}
			item.Reads = append(item.Reads, indexedRead{Query: queries[r.SQL], Objects: r.Objects,
				Recorded: answerID(r.Recorded), Answer: answerID(r.Answer), Changed: r.Changed})
		}
		out.Actions = append(out.Actions, item)
	}
	return json.Marshal(out)
}

func answerKey(a scripts.ReadAnswer) string {
	value := ""
	if a.Value != nil {
		value = *a.Value
	}
	return fmt.Sprintf("%q:%d:%q:%t:%q", a.Digest, a.Rows, a.Error, a.Value != nil, value)
}

func (p *PlanFile) decodeIndexed(decoder *json.Decoder) error {
	var wire indexedPlan
	if err := decoder.Decode(&wire); err != nil {
		return err
	}
	file := PlanFile(wire.plainPlan)
	index, err := file.scriptIndex()
	if err != nil {
		return err
	}
	if wire.Actions != nil {
		file.Actions = make([]scripts.Pending, 0, len(wire.Actions))
	}
	var queries, answers int
	for _, item := range wire.Actions {
		action := item.Pending
		s, ok := index[item.ScriptID]
		if !ok {
			return fmt.Errorf("action references unknown script %q", item.ScriptID)
		}
		action.Script = s
		for _, r := range item.Reads {
			if r.Query < 1 || r.Query > len(wire.Queries) || r.Query > queries+1 {
				return fmt.Errorf("script %q references invalid query %d", s.ID, r.Query)
			}
			queries = max(queries, r.Query)
			for _, id := range []int{r.Recorded, r.Answer} {
				if id < 0 || id > len(wire.Answers) || id > answers+1 {
					return fmt.Errorf("script %q references invalid read answer", s.ID)
				}
				answers = max(answers, id)
			}
			read := scripts.PlannedRead{Read: scripts.Read{SQL: wire.Queries[r.Query-1], Objects: r.Objects}, Changed: r.Changed}
			if r.Recorded > 0 {
				read.Recorded = &wire.Answers[r.Recorded-1]
			}
			if r.Answer > 0 {
				read.Answer = &wire.Answers[r.Answer-1]
			}
			action.Reads = append(action.Reads, read)
		}
		file.Actions = append(file.Actions, action)
	}
	if queries != len(wire.Queries) || answers != len(wire.Answers) {
		return fmt.Errorf("plan has unused queries or answers")
	}
	*p = file
	return nil
}
