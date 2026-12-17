package main

import (
	"encoding/json"

	"github.com/flanksource/sqlglot-go/database/migrate/security"
	"github.com/flanksource/sqlglot-go/database/migrate/workflow"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ApplyOutput", func() {
	It("adds the generated password files to the result, and nothing when there are none", func() {
		result := workflow.ApplyResult{Hash: "abc", Outcome: "applied", Steps: 1}
		Expect(json.Marshal(ApplyOutput{Value: result})).To(MatchJSON(`{"hash": "abc", "outcome": "applied", "steps": 1}`))
		Expect(json.Marshal(ApplyOutput{Value: result, Passwords: []security.PasswordFile{{Login: "runner", Path: "/data/runner.password"}}})).
			To(MatchJSON(`{"hash": "abc", "outcome": "applied", "steps": 1, "passwords": [{"login": "runner", "path": "/data/runner.password"}]}`))
	})
})
