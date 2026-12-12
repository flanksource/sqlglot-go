package csvdata

import (
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
)

type exportSettings struct {
	Partition    []string        `yaml:"partition"`
	Path         string          `yaml:"path"`
	Describe     []string        `yaml:"describe"`
	Match        []string        `yaml:"match"`
	Normalize    exportNormalize `yaml:"normalize"`
	OverrideRoot string          `yaml:"overrideRoot"`
}

type exportNormalize struct {
	Partition []string `yaml:"partition"`
	Row       []string `yaml:"row"`
}

var exportPlaceholder = regexp.MustCompile(`\{([^{}]*)\}`)

func (e *exportSettings) validate() error {
	if e == nil {
		return nil
	}
	for _, name := range slices.Concat(e.Partition, e.Describe, e.Match, e.Normalize.Partition, e.Normalize.Row) {
		if !identifier.MatchString(name) {
			return fmt.Errorf("invalid column %q", name)
		}
	}
	if e.OverrideRoot != "" && !identifier.MatchString(e.OverrideRoot) {
		return fmt.Errorf("invalid overrideRoot layer %q", e.OverrideRoot)
	}
	if len(e.Normalize.Partition) > 0 && len(e.Partition) == 0 {
		return fmt.Errorf("normalize.partition requires partition")
	}
	partitionAndMatch := slices.Concat(e.Partition, e.Match)
	for _, name := range slices.Concat(e.Normalize.Partition, e.Normalize.Row) {
		if slices.ContainsFunc(partitionAndMatch, func(other string) bool { return strings.EqualFold(name, other) }) {
			return fmt.Errorf("normalized column %s cannot also be a partition or match column", name)
		}
	}
	if e.Path == "" {
		return nil
	}
	for _, match := range exportPlaceholder.FindAllStringSubmatch(e.Path, -1) {
		if !slices.ContainsFunc(e.Partition, func(name string) bool { return strings.EqualFold(name, match[1]) }) {
			return fmt.Errorf("path placeholder {%s} must be a partition column", match[1])
		}
	}
	sample := exportPlaceholder.ReplaceAllString(e.Path, "x")
	if !fs.ValidPath(sample) || strings.ContainsAny(sample, "\\*?[]{}") || !strings.HasSuffix(sample, ".csv") {
		return fmt.Errorf("path %q must be a relative .csv path", e.Path)
	}
	return nil
}
