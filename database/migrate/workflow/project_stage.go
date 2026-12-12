package workflow

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"text/template"

	bundle "github.com/flanksource/sqlglot-go/database/migrate"
	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
	backend "github.com/flanksource/sqlglot-go/database/migrate/scripts/sqlserver"
)

type ProjectStage struct {
	Select []string `yaml:"select"`
	Schema bool     `yaml:"schema"`
	Order  int      `yaml:"order"`
}

// DeploymentStages lists the stages with sources under the project's active selection.
func (project *Project) DeploymentStages(labels []string) ([]string, error) {
	selected, err := project.selectAdditional(labels)
	if err != nil {
		return nil, err
	}
	stages := selected.config.Stages
	names := slices.Collect(maps.Keys(stages))
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(stages[a].Order, stages[b].Order), cmp.Compare(a, b))
	})
	eligible := names[:0]
	for _, name := range names {
		stage := stages[name]
		selector, err := parseLabelSelectors(stage.Select)
		if err != nil {
			return nil, fmt.Errorf("stage %s: %w", name, err)
		}
		if slices.ContainsFunc(selected.files, func(file ProjectFile) bool {
			return selectedForStage(file, stage, selector)
		}) {
			eligible = append(eligible, name)
		}
	}
	return eligible, nil
}

func selectedForStage(file ProjectFile, stage ProjectStage, selectors labelSelectors) bool {
	return selectors.keep(file.Labels) && (file.Kind != HCLContent || stage.Schema)
}

type ProjectHistory struct {
	backend.HistoryImport `yaml:",inline"`
	Select                []string `yaml:"select"`
}

func (cfg ProjectConfig) validateStages() error {
	for name, stage := range cfg.Stages {
		if !projectAliasName.MatchString(name) {
			return fmt.Errorf("invalid stage name %q", name)
		}
		if _, err := parseLabelSelectors(stage.Select); err != nil {
			return fmt.Errorf("stage %s: %w", name, err)
		}
	}
	for group, names := range cfg.Groups {
		seen := map[string]bool{}
		if !projectAliasName.MatchString(group) || len(names) == 0 {
			return fmt.Errorf("invalid stage group %q", group)
		}
		for _, name := range names {
			if _, exists := cfg.Stages[name]; !exists || seen[name] {
				return fmt.Errorf("group %s references an undefined or duplicate stage %q", group, name)
			}
			seen[name] = true
		}
	}
	for _, pattern := range cfg.RequireMapped {
		if !validProjectGlob(pattern) {
			return fmt.Errorf("invalid requireMapped glob %q", pattern)
		}
	}
	if cfg.History != nil {
		if err := cfg.History.Validate(); err != nil {
			return fmt.Errorf("history: %w", err)
		}
		if _, err := parseLabelSelectors(cfg.History.Select); err != nil {
			return fmt.Errorf("history: %w", err)
		}
	}
	return nil
}

func (project *Project) stage(name string, params map[string]string, force bool) (*Project, bundle.DeploymentStage, error) {
	if project == nil {
		return nil, bundle.DeploymentStage{}, fmt.Errorf("stage %q requires %s", name, ProjectConfigName)
	}
	definition, exists := project.config.Stages[name]
	if !exists {
		return nil, bundle.DeploymentStage{}, fmt.Errorf("stage %q is not defined in %s", name, ProjectConfigName)
	}
	if len(project.unmapped) > 0 {
		return nil, bundle.DeploymentStage{}, fmt.Errorf("required sources are unmapped: %s", strings.Join(project.unmapped, ", "))
	}
	selectors, err := parseLabelSelectors(definition.Select)
	if err != nil {
		return nil, bundle.DeploymentStage{}, err
	}
	stage := bundle.DeploymentStage{Stage: scripts.Stage{Name: name, Schema: definition.Schema}, Ledger: project.config.Ledger, Force: force}
	resolved := *project
	resolved.files = nil
	schema := false
	for _, file := range project.files {
		selected := selectedForStage(file, definition, selectors)
		if file.Kind == HCLContent {
			if selected {
				schema = true
				resolved.files = append(resolved.files, file)
			}
			continue
		}
		if header := rejectedHeader(file.Content, project.config.RejectHeaders); header != "" {
			return nil, stage, fmt.Errorf("source %s has unsupported SQL header %q", file.Path, header)
		}
		if file.Template {
			content, err := renderProjectSQL(file, params)
			if err != nil {
				return nil, stage, err
			}
			file.Content = content
		}
		resolved.files = append(resolved.files, file)
		if selected {
			stage.Scripts = append(stage.Scripts, file.ID)
		}
	}
	if !schema && len(stage.Scripts) == 0 {
		return nil, stage, fmt.Errorf("stage %q selected no migration sources", name)
	}
	stage.History, err = resolved.historyImport()
	return &resolved, stage, err
}

func (project *Project) selectAdditional(selectors []string) (*Project, error) {
	labels, err := parseLabelSelectors(selectors)
	if err != nil {
		return nil, err
	}
	selected := *project
	selected.selectors = slices.Concat(project.selectors, selectors)
	selected.files = slices.DeleteFunc(slices.Clone(project.files), func(file ProjectFile) bool {
		return !labels.keep(file.Labels)
	})
	return &selected, selected.requireSources()
}

func (project *Project) historyImport() (*backend.HistoryImport, error) {
	config := project.config.History
	if config == nil {
		return nil, nil
	}
	selectors, err := parseLabelSelectors(config.Select)
	if err != nil {
		return nil, err
	}
	history := config.HistoryImport
	for _, file := range project.files {
		if file.Kind == SQLContent && selectors.keep(file.Labels) {
			history.Scripts = append(history.Scripts, file.ID)
		}
	}
	return &history, nil
}

func renderProjectSQL(file ProjectFile, params map[string]string) (string, error) {
	values := make(map[string]string, len(params))
	for key, value := range params {
		values[key] = "N'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	var output bytes.Buffer
	program, err := template.New(file.Path).Option("missingkey=error").Parse(file.Content)
	if err == nil {
		err = program.Execute(&output, values)
	}
	return output.String(), err
}

func rejectedHeader(sql string, prefixes []string) string {
	for len(prefixes) > 0 {
		sql = strings.TrimSpace(strings.TrimPrefix(sql, "\ufeff"))
		if strings.HasPrefix(sql, "--") {
			_, sql, _ = strings.Cut(sql, "\n")
			continue
		}
		body, ok := strings.CutPrefix(sql, "/*")
		if !ok {
			break
		}
		for _, prefix := range prefixes {
			if strings.HasPrefix(strings.TrimSpace(body), prefix) {
				return prefix
			}
		}
		sql = afterBlockComment(body)
	}
	return ""
}

func afterBlockComment(body string) string {
	depth := 1
	for i := 0; i+1 < len(body); i++ {
		switch body[i : i+2] {
		case "/*":
			depth++
			i++
		case "*/":
			depth--
			if depth == 0 {
				return body[i+2:]
			}
			i++
		}
	}
	return ""
}
