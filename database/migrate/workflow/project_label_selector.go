package workflow

// LabelSelector is a parsed list of project label selectors, the grammar of a
// project's select: "key=pattern" includes, "!key=pattern" excludes and
// "?key=pattern" optional includes.
type LabelSelector struct{ selectors labelSelectors }

// ParseLabelSelector parses label selector entries.
func ParseLabelSelector(entries []string) (LabelSelector, error) {
	selectors, err := parseLabelSelectors(entries)
	return LabelSelector{selectors: selectors}, err
}

// Matches reports whether a source's labels satisfy every selector.
func (s LabelSelector) Matches(labels map[string][]string) bool { return s.selectors.keep(labels) }
