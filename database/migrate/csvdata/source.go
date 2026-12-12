package csvdata

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/flanksource/sqlglot-go/internal/migrationprogress"
	"gopkg.in/yaml.v3"
)

const ConfigName = "AS.csv.yaml"

type ValueSettings struct {
	Blank         string                   `yaml:"blank" json:"blank,omitempty"`
	NullTokens    []string                 `yaml:"nullTokens" json:"nullTokens,omitempty"`
	NullTokenCase string                   `yaml:"nullTokenCase" json:"nullTokenCase,omitempty"`
	Columns       map[string]ValueSettings `yaml:"columns" json:"columns,omitempty"`
}

type Settings struct {
	Key           []string      `yaml:"key" json:"key,omitempty"`
	Delimiter     string        `yaml:"delimiter" json:"delimiter,omitempty"`
	Dialect       string        `yaml:"dialect" json:"dialect,omitempty"`
	IgnoreColumns []string      `yaml:"ignoreColumns" json:"ignoreColumns,omitempty"`
	Phase         string        `yaml:"phase" json:"phase,omitempty"`
	Delete        string        `yaml:"delete" json:"delete,omitempty"`
	Values        ValueSettings `yaml:"values" json:"values"`
}

type tableSettings struct {
	Settings      `yaml:",inline"`
	Sources       []string        `yaml:"sources"`
	SnapshotFiles []string        `yaml:"snapshotFiles"`
	Filter        string          `yaml:"filter"`
	Export        *exportSettings `yaml:"export"`
}

type sidecar struct {
	Settings `yaml:",inline"`
	Version  int    `yaml:"version"`
	Table    string `yaml:"table"`
}

type csvMapping struct {
	sidecar
	body []byte
}

type layer struct {
	Values        []string `yaml:"values"`
	Match         []string `yaml:"match"`
	ValuePattern  string   `yaml:"valuePattern"`
	DefaultFilter string   `yaml:"defaultFilter"`
}

type config struct {
	Version  int `yaml:"version"`
	Defaults struct {
		Settings     `yaml:",inline"`
		Schema       string `yaml:"schema"`
		TablePattern string `yaml:"tablePattern"`
	} `yaml:"defaults"`
	Tables          map[string]tableSettings `yaml:"tables"`
	Layers          map[string]layer         `yaml:"layers"`
	Transformers    map[string]transformer   `yaml:"transformers"`
	RollbackOptions *RollbackOptions         `yaml:"rollbackOptions"`
}

type File struct {
	Path        string            `json:"path"`
	Table       string            `json:"table"`
	Route       string            `json:"route"`
	Tags        map[string]string `json:"tags"`
	Hash        string            `json:"hash"`
	settings    Settings
	contents    []byte
	sourceLines int
}

type Bundle struct {
	Files           []File
	Unmatched       []string
	Filters         map[string][]string
	Hash            string
	snapshots       map[string][]string
	tableFilters    map[string]rowFilter
	rollbackOptions *RollbackOptions
	selectedTables  []string
}

var identifier = regexp.MustCompile(`^[\pL_][\pL\pN_@$#]*$`)

func loadYAML(body []byte, destination any) error {
	decoder := yaml.NewDecoder(bytes.NewReader(body))
	decoder.KnownFields(true)
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return fmt.Errorf("expected a single YAML document")
	}
	return nil
}

// Load reads the CSV sources, running any declared transformers, and checks their settings.
func Load(ctx context.Context, options Options) (Bundle, error) {
	if options.Files == nil {
		return Bundle{}, fmt.Errorf("CSV migrations require captured source files")
	}
	if options.Phase != "" && !contains([]string{"pre-rules", "post-rules"}, options.Phase) {
		return Bundle{}, fmt.Errorf("unknown CSV phase %q", options.Phase)
	}
	var cfg config
	var result Bundle
	root, schema := options.Files, options.Schema
	migrationprogress.Update(ctx, "Discovering CSV files", 0, 0)
	files, err := discoverSources(ctx, root)
	if err != nil {
		return result, err
	}
	var global []byte
	if mode, exists := files[ConfigName]; exists {
		global, err = readMapping(ctx, root, ConfigName, mode)
		if err != nil {
			return result, err
		}
		if err := loadYAML(global, &cfg); err != nil {
			return result, fmt.Errorf("%s: %w", ConfigName, err)
		}
		if cfg.Version != 1 {
			return result, fmt.Errorf("%s: expected version 1", ConfigName)
		}
	}
	if err := cfg.RollbackOptions.validate(); err != nil {
		return result, fmt.Errorf("%s: %w", ConfigName, err)
	}
	result.rollbackOptions = cfg.RollbackOptions
	if cfg.Defaults.Schema != "" {
		schema = cfg.Defaults.Schema
	}
	var pattern *regexp.Regexp
	if cfg.Defaults.TablePattern != "" {
		pattern, err = regexp.Compile("^(?:" + cfg.Defaults.TablePattern + ")$")
		if err != nil {
			return result, fmt.Errorf("invalid tablePattern: %w", err)
		}
		names := pattern.SubexpNames()
		index := pattern.SubexpIndex("table")
		named := 0
		for _, name := range names {
			if name != "" {
				named++
			}
		}
		if index < 0 || named != 1 || !identifier.MatchString(schema) {
			return result, fmt.Errorf("tablePattern requires one table capture and a valid schema")
		}
	}
	for table, settings := range cfg.Tables {
		if !validTable(table) {
			return result, fmt.Errorf("invalid qualified table %q", table)
		}
		for _, pattern := range settings.Sources {
			if !fs.ValidPath(pattern) || strings.Contains(pattern, "\\") || !doublestar.ValidatePattern(pattern) {
				return result, fmt.Errorf("%s: invalid source pattern %q", table, pattern)
			}
		}
		if !snapshotPolicy(settings.Delete) && settings.SnapshotFiles != nil {
			return result, fmt.Errorf("%s: snapshotFiles requires snapshot deletion", table)
		}
		if snapshotPolicy(settings.Delete) && len(settings.SnapshotFiles) == 0 {
			return result, fmt.Errorf("%s: snapshot requires snapshotFiles", table)
		}
		for _, source := range settings.SnapshotFiles {
			if !fs.ValidPath(source) || strings.ContainsAny(source, "\\*?[]{}") || !strings.HasSuffix(source, ".csv") {
				return result, fmt.Errorf("%s: invalid snapshot path %q", table, source)
			}
		}
		if err := settings.Export.validate(); err != nil {
			return result, fmt.Errorf("%s: %s: export: %w", ConfigName, table, err)
		}
		if settings.Filter != "" {
			filter, err := compileRowFilter(settings.Filter)
			if err != nil {
				return result, fmt.Errorf("%s: %s: filter: %w", ConfigName, table, err)
			}
			if result.tableFilters == nil {
				result.tableFilters = make(map[string]rowFilter)
			}
			result.tableFilters[table] = filter
		}
	}
	if snapshotPolicy(cfg.Defaults.Delete) {
		return result, fmt.Errorf("snapshot deletion requires a table declaration")
	}
	if err := validateTransformers(cfg.Transformers); err != nil {
		return result, fmt.Errorf("%s: %w", ConfigName, err)
	}
	layers, err := compileLayers(cfg.Layers, options.Filters)
	if err != nil {
		return result, err
	}
	result.Filters = make(map[string][]string, len(layers))
	for name, layer := range layers {
		result.Filters[name] = layer.selected
	}
	result.snapshots = make(map[string][]string)
	for table, settings := range cfg.Tables {
		result.snapshots[table] = settings.SnapshotFiles
	}
	inputHashes := map[string]string{ConfigName: digest(global)}
	if len(cfg.Transformers) != 0 {
		migrationprogress.Update(ctx, "Running CSV transformers", 0, 0)
	}
	generated, err := transformRun{root: root, options: options, layers: result.Filters, files: files, hashes: inputHashes}.runTransformers(ctx, cfg.Transformers)
	if err != nil {
		return result, err
	}
	for name := range generated {
		files[name] = 0
	}
	paths := sortedKeys(files)
	mappings, err := loadMappings(ctx, root, files, paths, generated)
	if err != nil {
		return result, err
	}
	paths = slices.DeleteFunc(paths, func(name string) bool { return !strings.HasSuffix(name, ".csv") })
	selectedLines := 0
	for i, name := range paths {
		migrationprogress.Update(ctx, name, i, len(paths))
		body, virtual := generated[name]
		source := csvFile{name: name, mode: files[name], mapping: mappings[name], generated: body, virtual: virtual}
		if err := source.validate(); err != nil {
			return result, err
		}
		file, err := loadFile(ctx, root, cfg, source, schema, pattern, layers, inputHashes)
		if err != nil {
			return result, fmt.Errorf("%s: %w", name, err)
		}
		if file.Table == "" {
			result.Unmatched = append(result.Unmatched, name)
		}
		if file.contents != nil {
			result.Files = append(result.Files, file)
			if options.Phase == "" || options.Phase == file.settings.Phase {
				selectedLines += file.sourceLines
			}
		}
	}
	migrationprogress.Update(ctx, "CSV lines "+migrationprogress.FormatCount(selectedLines), len(paths), len(paths))
	result.Hash = jsonDigest(inputHashes)
	return result, nil
}

type csvFile struct {
	name      string
	mode      fs.FileMode
	mapping   csvMapping
	generated []byte
	// virtual marks a file a transformer generated; generated holds its contents.
	virtual bool
}

func (file csvFile) validate() error {
	if !file.mode.IsRegular() && file.mode&fs.ModeSymlink == 0 {
		return fmt.Errorf("CSV source %s is not a regular file", file.name)
	}
	return nil
}

func (file csvFile) openLink(ctx context.Context, root fs.FS) (fs.File, error) {
	source, ok := root.(SourceFS)
	if !ok {
		return nil, fmt.Errorf("CSV source %s is a symbolic link without a disk root", file.name)
	}
	return source.OpenLink(ctx, file.name)
}

func readMapping(ctx context.Context, root fs.FS, name string, mode fs.FileMode) (_ []byte, returnErr error) {
	file := csvFile{name: name, mode: mode}
	if err := file.validate(); err != nil {
		return nil, err
	}
	if mode.IsRegular() {
		return fs.ReadFile(root, name)
	}
	link, err := file.openLink(ctx, root)
	if err != nil {
		return nil, err
	}
	defer func() { returnErr = errors.Join(returnErr, link.Close()) }()
	return io.ReadAll(link)
}

func loadMappings(ctx context.Context, root fs.FS, files map[string]fs.FileMode, paths []string, generated map[string][]byte) (map[string]csvMapping, error) {
	mappings := make(map[string]csvMapping)
	for _, name := range paths {
		if name == ConfigName || !IsConfigPath(name) {
			continue
		}
		if path.Base(name) == ConfigName {
			return nil, fmt.Errorf("nested %s", name)
		}
		csv := strings.TrimSuffix(name, ".yaml")
		if _, exists := files[csv]; !exists {
			return nil, fmt.Errorf("orphan CSV sidecar %s", name)
		}
		body, virtual := generated[name]
		if !virtual {
			var err error
			if body, err = readMapping(ctx, root, name, files[name]); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
		}
		mapping := csvMapping{body: body}
		if err := loadYAML(body, &mapping.sidecar); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if mapping.Version != 1 {
			return nil, fmt.Errorf("%s: sidecar expects version 1", name)
		}
		mappings[csv] = mapping
	}
	return mappings, nil
}

func loadFile(ctx context.Context, root fs.FS, cfg config, source csvFile, schema string, pattern *regexp.Regexp, layers map[string]compiledLayer, hashes map[string]string) (_ File, returnErr error) {
	name, local := source.name, source.mapping
	file := File{Path: name}
	var err error
	var link fs.File
	if source.mode&fs.ModeSymlink != 0 {
		link, err = source.openLink(ctx, root)
		if err != nil {
			return file, err
		}
		defer func() { returnErr = errors.Join(returnErr, link.Close()) }()
	}
	for table, settings := range cfg.Tables {
		for _, glob := range settings.Sources {
			if !doublestar.MatchUnvalidated(glob, name) {
				continue
			}
			if file.Table != "" && file.Table != table {
				return file, fmt.Errorf("conflicting table mappings")
			}
			file.Table, file.Route = table, "sources"
		}
	}
	if local.Table != "" {
		if !validTable(local.Table) || (file.Table != "" && local.Table != file.Table) {
			return file, fmt.Errorf("invalid or conflicting sidecar table")
		}
		file.Table, file.Route = local.Table, "sidecar"
	}
	if file.Table == "" && pattern != nil {
		if match := pattern.FindStringSubmatch(name); match != nil {
			table := match[pattern.SubexpIndex("table")]
			if !identifier.MatchString(table) {
				return file, fmt.Errorf("invalid inferred table")
			}
			file.Table, file.Route = schema+"."+table, "tablePattern"
		}
	}
	if file.Table == "" {
		if local.body != nil {
			return file, fmt.Errorf("sidecar requires a target table")
		}
		return file, nil
	}
	file.Tags, err = classify(name, layers)
	if err != nil {
		return file, err
	}
	for name, value := range file.Tags {
		if !contains(layers[name].selected, value) {
			return file, nil
		}
	}
	settings := cfg.Tables[file.Table].Settings
	if snapshotPolicy(local.Delete) || (snapshotPolicy(settings.Delete) && local.Delete != "") {
		return file, fmt.Errorf("snapshot deletion can only be set at table scope")
	}
	file.settings = Settings{Delimiter: ",", Delete: "explicit", Phase: "pre-rules", Values: ValueSettings{Blank: "empty-string", NullTokens: []string{`\N`}, NullTokenCase: "sensitive"}}
	file.settings.merge(cfg.Defaults.Settings)
	file.settings.merge(settings)
	file.settings.merge(local.Settings)
	if err := file.settings.validate(); err != nil {
		return file, err
	}
	if local.body != nil {
		hashes[name+".yaml"] = digest(local.body)
	}
	switch {
	case source.virtual:
		file.contents = source.generated
	case link != nil:
		file.contents, err = io.ReadAll(link)
	default:
		file.contents, err = fs.ReadFile(root, name)
	}
	if err != nil {
		return file, err
	}
	if len(file.contents) == 0 {
		return file, fmt.Errorf("missing CSV header")
	}
	file.sourceLines = countSourceLines(file.contents)
	file.Hash = digest(file.contents)
	hashes[name] = file.Hash
	if file.settings.Dialect == "" {
		// Bind the default dialect so a change in defaults invalidates reviewed plans.
		hashes[name] = jsonDigest([2]string{file.Hash, file.settings.csvDialect()})
	}
	return file, nil
}

func countSourceLines(body []byte) int {
	lines := bytes.Count(body, []byte{'\n'})
	if carriageReturns := bytes.Count(body, []byte{'\r'}); carriageReturns > 0 {
		lines += carriageReturns - bytes.Count(body, []byte{'\r', '\n'})
	}
	if len(body) > 0 && body[len(body)-1] != '\n' && body[len(body)-1] != '\r' {
		lines++
	}
	return lines
}

func validTable(table string) bool {
	schema, name, ok := strings.Cut(table, ".")
	return ok && identifier.MatchString(schema) && identifier.MatchString(name)
}

func contains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func jsonDigest(value any) string {
	body, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return digest(body)
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (f File) untagged() bool {
	for _, tag := range f.Tags {
		if tag != "none" {
			return false
		}
	}
	return true
}

func IsConfigPath(name string) bool {
	return path.Base(name) == ConfigName || strings.HasSuffix(name, ".csv.yaml")
}
