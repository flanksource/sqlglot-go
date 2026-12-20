package mssqlcatalog

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"unicode/utf16"
)

// DefinitionDigest matches HASHBYTES on SQL Server's nvarchar module text.
func DefinitionDigest(body string) string {
	codes := utf16.Encode([]rune(body))
	raw := make([]byte, len(codes)*2)
	for i, v := range codes {
		binary.LittleEndian.PutUint16(raw[2*i:], v)
	}
	return fmt.Sprintf("%X", sha256.Sum256(raw))
}

func resolveDefinitions(ctx context.Context, q Queryer, scope Scope, rows []Routine) ([]Routine, error) {
	var changed []string
	byName := map[string]*Routine{}
	for i := range rows {
		r := &rows[i]
		if r.Definition == nil {
			continue
		}
		prior, hit, err := cachedDefinition(scope, r)
		if err != nil {
			return nil, err
		}
		if hit {
			r.Definition = &prior
			continue
		}
		changed = append(changed, r.Name)
		byName[r.Name] = r
	}
	scope.PriorDefinition = nil
	scope.DefinitionByDigest = nil
	for names := range slices.Chunk(changed, 500) {
		scope.Names = names
		fresh, err := Routines(ctx, q, scope)
		if err != nil {
			return nil, err
		}
		for _, r := range fresh {
			old := byName[r.Name]
			if old == nil || r.Definition == nil || DefinitionDigest(*r.Definition) != *old.Definition {
				return nil, fmt.Errorf("routine %s.%s changed during inspection", r.Schema, r.Name)
			}
			*old = r
			delete(byName, r.Name)
		}
	}
	if len(byName) != 0 {
		return nil, fmt.Errorf("%d routines disappeared during inspection", len(byName))
	}
	return rows, nil
}

func cachedDefinition(scope Scope, r *Routine) (string, bool, error) {
	if scope.PriorDefinition != nil {
		prior := scope.PriorDefinition(r.Schema, r.Name)
		if prior != "" && DefinitionDigest(prior) == *r.Definition {
			return prior, true, nil
		}
	}
	if scope.DefinitionByDigest == nil {
		return "", false, nil
	}
	body, found, err := scope.DefinitionByDigest(*r.Definition)
	if err != nil {
		return "", false, fmt.Errorf("cached definition for %s.%s: %w", r.Schema, r.Name, err)
	}
	if found && DefinitionDigest(body) != *r.Definition {
		return "", false, fmt.Errorf("cached definition digest mismatch for %s.%s", r.Schema, r.Name)
	}
	return body, found, nil
}
