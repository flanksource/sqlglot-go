package migrate

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/oipa"
	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
	backend "github.com/flanksource/sqlglot-go/database/migrate/scripts/sqlserver"
)

type ScriptPolicy struct {
	Functions            []backend.Function
	Dependencies         map[string][]scripts.Dependency
	ExplicitDependencies []string
}

// WithScriptPolicy enables SQL Server dependency tracking for named script paths.
func WithScriptPolicy(policy ScriptPolicy) Option {
	return func(o *options) { o.scriptPolicy = &policy }
}

func refuseScriptPolicy(cfg options, dialect string) error {
	if cfg.scriptPolicy != nil {
		return fmt.Errorf("%s migrations do not support script dependency policies; only SQL Server does", dialect)
	}
	return nil
}

func scriptOptions(db *sql.DB, bundle sqlServerBundle, cfg options) (backend.Options, error) {
	items := bundle.scripts
	opts := backend.Options{DB: db, Scope: migrationScope(sqlServerSchema, cfg.name), Scripts: items, Phase: cfg.scriptPhase}
	if cfg.oipaDeploy != nil {
		context, err := cfg.oipaDeploy.Script()
		if err != nil {
			return opts, err
		}
		for i, item := range items {
			if legacyOIPAGuard(item.SQL) {
				return opts, fmt.Errorf("%s uses a Java dataset guard; convert it to a native SQL migration before deploying it", item.Path)
			}
			if item.Phase == scripts.Pre {
				context.DependsOn = append(context.DependsOn, item.ID)
				items[i].Always = true
			} else if cfg.oipaDeploy.ForcePost {
				items[i].Always = true
			}
		}
		opts.Scope, opts.OIPAHistory = oipa.LedgerScope, true
		items = append(items, context)
		opts.Scripts = items
	}
	if cfg.scriptPolicy == nil {
		return opts, nil
	}
	opts.Functions = cfg.scriptPolicy.Functions
	declared := make(map[string]bool, len(items))
	for i := range items {
		id := items[i].ID
		declared[id] = true
		items[i].Dependencies = cfg.scriptPolicy.Dependencies[id]
		items[i].ExplicitDependencies = slices.Contains(cfg.scriptPolicy.ExplicitDependencies, id)
	}
	for id := range cfg.scriptPolicy.Dependencies {
		if !declared[id] {
			return opts, fmt.Errorf("script policy references missing script %s", id)
		}
	}
	for _, id := range cfg.scriptPolicy.ExplicitDependencies {
		if !declared[id] {
			return opts, fmt.Errorf("explicit policy references missing script %s", id)
		}
	}
	return opts, nil
}

func legacyOIPAGuard(sql string) bool {
	for {
		sql = strings.TrimSpace(strings.TrimPrefix(sql, "\ufeff"))
		if strings.HasPrefix(sql, "--") {
			_, sql, _ = strings.Cut(sql, "\n")
			continue
		}
		content, ok := strings.CutPrefix(sql, "/*")
		if !ok {
			return false
		}
		if body := strings.TrimSpace(content); strings.HasPrefix(body, "if:") || strings.HasPrefix(body, "applies:") {
			return true
		}
		sql = afterBlockComment(content)
	}
}

func afterBlockComment(comment string) string {
	depth := 1
	for i := 0; i+1 < len(comment); i++ {
		switch comment[i : i+2] {
		case "/*":
			depth++
			i++
		case "*/":
			depth--
			if depth == 0 {
				return comment[i+2:]
			}
			i++
		}
	}
	return ""
}
