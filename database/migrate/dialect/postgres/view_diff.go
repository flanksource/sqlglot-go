package postgres

import (
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
)

func viewHeader(v *migrate.View) string {
	var cols, opts []string
	for _, c := range v.Columns {
		cols = append(cols, atlasdriver.QuoteIdent(c.Name))
	}
	if v.SecurityBarrier {
		opts = append(opts, "security_barrier=true")
	}
	if v.SecurityInvoker {
		opts = append(opts, "security_invoker=true")
	}
	if v.CheckOption != "" {
		opts = append(opts, "check_option="+strings.ToLower(v.CheckOption))
	}
	var header string
	if len(cols) > 0 {
		header = " (" + strings.Join(cols, ", ") + ")"
	}
	if len(opts) > 0 {
		header += " WITH (" + strings.Join(opts, ", ") + ")"
	}
	return header
}
