package main

import (
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Migration plan diagnostics", func() {
	It("identifies a failure to open the target as a connection failure", func() {
		path := filepath.Join(GinkgoT().TempDir(), "missing.db")
		cmd := newRootCommand(strings.NewReader(""))
		cmd.SetArgs([]string{"migrate", "plan", "--dsn", path})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("connect to migration target")))
	})
})
