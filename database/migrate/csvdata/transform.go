package csvdata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	osexec "os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	clickyexec "github.com/flanksource/clicky/exec"
)

// OptionsFileEnv names the variable holding the absolute path of a transformer's TransformRequest JSON.
const OptionsFileEnv = "SQLGLOT_OPTIONS_FILE"

const defaultTransformTimeout = 5 * time.Minute

var transformerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

type transformer struct {
	Command []string          `yaml:"command"`
	Inputs  []string          `yaml:"inputs"`
	Output  string            `yaml:"output"`
	Timeout string            `yaml:"timeout"`
	Phase   string            `yaml:"phase"`
	Options map[string]string `yaml:"options"`
}

// TransformTarget is what a transformer reads besides its source files: the
// migration target database (DSN) or a file (Path). Kind is derived.
type TransformTarget struct {
	Kind   string `json:"kind"`
	DSN    string `json:"dsn,omitempty"`
	Driver string `json:"driver,omitempty"`
	Schema string `json:"schema,omitempty"`
	Path   string `json:"path,omitempty"`
}

type TransformSource struct {
	Dir   string   `json:"dir"`
	Files []string `json:"files"`
}

// TransformRequest is the contract written to SQLGLOT_OPTIONS_FILE for each transformer run.
type TransformRequest struct {
	Transformer string              `json:"transformer"`
	Source      TransformSource     `json:"source"`
	Target      TransformTarget     `json:"target"`
	OutputDir   string              `json:"outputDir"`
	Phase       string              `json:"phase,omitempty"`
	Layers      map[string][]string `json:"layers,omitempty"`
	Options     map[string]string   `json:"options,omitempty"`
}

// ReadTransformRequest decodes and validates the request a transformer was started with.
func ReadTransformRequest(name string) (TransformRequest, error) {
	var request TransformRequest
	if name == "" {
		return request, fmt.Errorf("%s is not set", OptionsFileEnv)
	}
	// #nosec G304 -- name is the options file sqlglot created and handed to this transformer.
	body, err := os.ReadFile(name)
	if err != nil {
		return request, err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return request, fmt.Errorf("%s: %w", name, err)
	}
	if request.Transformer == "" || request.Source.Dir == "" || request.OutputDir == "" {
		return request, fmt.Errorf("%s: transformer, source.dir and outputDir are required", name)
	}
	if _, err := request.Target.resolve(); err != nil {
		return request, fmt.Errorf("%s: %w", name, err)
	}
	return request, nil
}

func (t TransformTarget) resolve() (TransformTarget, error) {
	switch {
	case t.DSN != "" && t.Path != "":
		return t, fmt.Errorf("transform target takes a database DSN or a file path, not both")
	case t.DSN != "":
		t.Kind = "db"
	case t.Path != "":
		t.Kind = "file"
	default:
		return t, fmt.Errorf("transformers require a target database or file")
	}
	return t, nil
}

func (t transformer) validate(name string) (time.Duration, error) {
	if !transformerName.MatchString(name) {
		return 0, fmt.Errorf("invalid transformer name %q", name)
	}
	if len(t.Command) == 0 || t.Command[0] == "" {
		return 0, fmt.Errorf("transformer %s: command is required", name)
	}
	for _, pattern := range t.Inputs {
		if !fs.ValidPath(pattern) || strings.Contains(pattern, "\\") || !doublestar.ValidatePattern(pattern) {
			return 0, fmt.Errorf("transformer %s: invalid input pattern %q", name, pattern)
		}
	}
	if t.Output == "" || t.Output == "." || !fs.ValidPath(t.Output) || strings.ContainsAny(t.Output, "\\*?[]{}") {
		return 0, fmt.Errorf("transformer %s: invalid output %q", name, t.Output)
	}
	if t.Phase != "" && t.Phase != "pre-rules" && t.Phase != "post-rules" {
		return 0, fmt.Errorf("transformer %s: invalid phase %q", name, t.Phase)
	}
	if t.Timeout == "" {
		return defaultTransformTimeout, nil
	}
	timeout, err := time.ParseDuration(t.Timeout)
	if err != nil || timeout <= 0 {
		return 0, fmt.Errorf("transformer %s: invalid timeout %q", name, t.Timeout)
	}
	return timeout, nil
}

func validateTransformers(transformers map[string]transformer) error {
	names := sortedKeys(transformers)
	for i, name := range names {
		if _, err := transformers[name].validate(name); err != nil {
			return err
		}
		for _, other := range names[:i] {
			a, b := transformers[name].Output, transformers[other].Output
			if a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/") {
				return fmt.Errorf("transformers %s and %s write overlapping outputs", other, name)
			}
		}
	}
	return nil
}

type transformRun struct {
	root    fs.FS
	options Options
	layers  map[string][]string
	files   map[string]fs.FileMode
	hashes  map[string]string
}

// runTransformers executes once every transformer the selected phase runs and
// returns the CSV and sidecar files they generated, keyed by their virtual path.
func (r transformRun) runTransformers(ctx context.Context, declared map[string]transformer) (_ map[string][]byte, returnErr error) {
	transformers := maps.Clone(declared)
	maps.DeleteFunc(transformers, func(_ string, spec transformer) bool {
		return spec.Phase != "" && r.options.Phase != "" && spec.Phase != r.options.Phase
	})
	if len(transformers) == 0 {
		return nil, nil
	}
	disk, ok := r.root.(directory)
	if !ok {
		return nil, fmt.Errorf("transformers require a CSV root on disk")
	}
	target, err := r.options.Transform.resolve()
	if err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(disk.root.Name())
	if err != nil {
		return nil, err
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return nil, err
	}
	scratch, err := os.MkdirTemp("", "sqlglot-transform-")
	if err != nil {
		return nil, err
	}
	defer func() { returnErr = errors.Join(returnErr, os.RemoveAll(scratch)) }()
	generated := map[string][]byte{}
	for _, name := range sortedKeys(transformers) {
		spec := transformers[name]
		for existing := range r.files {
			if existing == spec.Output || strings.HasPrefix(existing, spec.Output+"/") {
				return nil, fmt.Errorf("transformer %s: output %s overlaps source file %s", name, spec.Output, existing)
			}
		}
		inputs, err := r.inputs(ctx, disk, name, spec.Inputs)
		if err != nil {
			return nil, err
		}
		options := maps.Clone(spec.Options)
		if options == nil && len(r.options.TransformOptions) > 0 {
			options = map[string]string{}
		}
		maps.Copy(options, r.options.TransformOptions)
		request := TransformRequest{Transformer: name, Source: TransformSource{Dir: dir, Files: inputs}, Target: target,
			OutputDir: filepath.Join(scratch, name, "output"), Phase: r.options.Phase, Layers: r.layers, Options: options}
		if err := r.exec(ctx, name, spec, request); err != nil {
			return nil, err
		}
		if err := collectOutput(request.OutputDir, spec.Output, generated); err != nil {
			return nil, fmt.Errorf("transformer %s: %w", name, err)
		}
	}
	return generated, nil
}

func (r transformRun) inputs(ctx context.Context, disk directory, name string, patterns []string) ([]string, error) {
	inputs := []string{}
	if len(patterns) == 0 {
		return inputs, nil
	}
	err := disk.walk(ctx, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		for _, pattern := range patterns {
			if !doublestar.MatchUnvalidated(pattern, file) {
				continue
			}
			if !entry.Type().IsRegular() {
				return fmt.Errorf("transformer %s: input %s is not a regular file", name, file)
			}
			body, err := fs.ReadFile(disk, file)
			if err != nil {
				return err
			}
			inputs = append(inputs, file)
			r.hashes["transform:"+name+":"+file] = digest(body)
			return nil
		}
		return nil
	})
	sort.Strings(inputs)
	return inputs, err
}

func (r transformRun) exec(ctx context.Context, name string, spec transformer, request TransformRequest) error {
	timeout, err := spec.validate(name)
	if err != nil {
		return err
	}
	// clicky exec falls back to bash for a command it cannot resolve, which
	// only reports exit 127; resolve it here so the error names the command.
	if _, err := osexec.LookPath(spec.Command[0]); err != nil {
		return fmt.Errorf("transformer %s: command %s not found on PATH: %w", name, spec.Command[0], err)
	}
	if err := os.MkdirAll(request.OutputDir, 0o700); err != nil {
		return err
	}
	body, err := json.MarshalIndent(request, "", "  ")
	if err != nil {
		return err
	}
	optionsFile := filepath.Join(filepath.Dir(request.OutputDir), "options.json")
	if err := os.WriteFile(optionsFile, body, 0o600); err != nil {
		return err
	}
	process := clickyexec.NewExec(spec.Command[0], spec.Command[1:]...).WithoutShell().WithCwd(request.Source.Dir).
		WithContext(ctx).WithTimeout(timeout).WithEnv(map[string]string{OptionsFileEnv: optionsFile}).Run()
	if result := process.Result(); !result.IsOk() {
		return fmt.Errorf("transformer %s exited with %d: %w\n%s", name, result.ExitCode, result.Error, tail(result.Stderr, 4096))
	}
	return nil
}

func collectOutput(dir, prefix string, generated map[string][]byte) (returnErr error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, root.Close()) }()
	return fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		virtual := path.Join(prefix, name)
		if !entry.Type().IsRegular() || (!strings.HasSuffix(virtual, ".csv") && !strings.HasSuffix(virtual, ".csv.yaml")) {
			return fmt.Errorf("unexpected output %s: only regular .csv and .csv.yaml files are allowed", virtual)
		}
		body, err := root.ReadFile(name)
		if err != nil {
			return err
		}
		generated[virtual] = body
		return nil
	})
}

func tail(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return "…" + text[len(text)-limit:]
}
