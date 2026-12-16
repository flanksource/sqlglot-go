package sqlserver

import (
	"encoding/hex"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
)

func (p PlanFile) HasSQLRefs() bool {
	return slices.ContainsFunc(p.Bundle.Scripts, func(s scripts.Script) bool { return s.SQLRef != nil })
}

func (p *PlanFile) compactSQL() error {
	if p.HasSQLRefs() {
		p.Bundle.Scripts = slices.Clone(p.Bundle.Scripts)
		p.Actions = slices.Clone(p.Actions)
		for i := range p.Bundle.Scripts {
			s := &p.Bundle.Scripts[i]
			if ref := s.SQLRef; ref != nil {
				if scripts.SourceHash(s.SQL) != ref.SHA256 {
					return fmt.Errorf("planning %s: SQL does not match SHA-256", ref.Path)
				}
				s.SQL = ""
			}
		}
		for i := range p.Actions {
			if p.Actions[i].Script.SQLRef != nil {
				p.Actions[i].Script.SQL = ""
			}
		}
	}
	return p.validateRefs()
}

func (p PlanFile) validateRefs() error {
	refs := map[string]scripts.SQLRef{}
	for _, s := range p.Bundle.Scripts {
		ref := s.SQLRef
		if ref == nil {
			continue
		}
		if p.Version < 4 || s.SQL != "" || !fs.ValidPath(ref.Path) || ref.Path == "." || strings.ContainsAny(ref.Path, "\\:\x00") {
			return fmt.Errorf("invalid SQL reference %q for %s", ref.Path, s.ID)
		}
		if digest, err := hex.DecodeString(ref.SHA256); err != nil || len(digest) != 32 {
			return fmt.Errorf("invalid SHA-256 for %s", ref.Path)
		}
		refs[s.ID] = *ref
	}
	for _, action := range p.Actions {
		s := action.Script
		ref, ok := refs[s.ID]
		if ok != (s.SQLRef != nil) || ok && (s.SQL != "" || ref != *s.SQLRef) {
			return fmt.Errorf("SQL reference for action %s differs from its bundle", s.ID)
		}
	}
	return nil
}

// Read every referenced body before any writes. The planner and executor
// use the same bytes even if the project changes during execution.
func (p PlanFile) resolveSQL(files fs.FS) (PlanFile, error) {
	if !p.HasSQLRefs() {
		return p, nil
	}
	p.Bundle.Scripts = slices.Clone(p.Bundle.Scripts)
	p.Actions = slices.Clone(p.Actions)
	bodies := map[string]string{}
	for i := range p.Bundle.Scripts {
		s := &p.Bundle.Scripts[i]
		ref := s.SQLRef
		if ref == nil {
			continue
		}
		if files == nil {
			return PlanFile{}, fmt.Errorf("SQL reference %s requires the project source", ref.Path)
		}
		body, ok := bodies[ref.Path]
		if !ok {
			data, err := fs.ReadFile(files, ref.Path)
			if err != nil {
				return PlanFile{}, fmt.Errorf("read referenced SQL %s: %w", ref.Path, err)
			}
			body = string(data)
			bodies[ref.Path] = body
		}
		if actual := scripts.SourceHash(body); actual != ref.SHA256 {
			return PlanFile{}, fmt.Errorf("SQL %s changed since planning: SHA-256 %s, expected %s", ref.Path, actual, ref.SHA256)
		}
		s.SQL = body
	}
	for i := range p.Actions {
		s := &p.Actions[i].Script
		if s.SQLRef != nil {
			s.SQL = bodies[s.SQLRef.Path]
		}
	}
	return p, nil
}
