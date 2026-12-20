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
		prior := scope.PriorDefinition(r.Schema, r.Name)
		if prior != "" && DefinitionDigest(prior) == *r.Definition {
			r.Definition = &prior
			continue
		}
		changed = append(changed, r.Name)
		byName[r.Name] = r
	}
	scope.PriorDefinition = nil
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
