package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// MaxHarnessManifestBytes bounds the size of a single external harness manifest file to prevent DoS.
const MaxHarnessManifestBytes = 64 * 1024

// LoadError reports a structured failure while loading an external harness manifest.
type LoadError struct {
	File  string
	ID    string
	Cause error
}

func (e *LoadError) Error() string {
	if e.ID != "" {
		return fmt.Sprintf("load harness manifest %s (id=%q): %v", e.File, e.ID, e.Cause)
	}
	return fmt.Sprintf("load harness manifest %s: %v", e.File, e.Cause)
}

func (e *LoadError) Unwrap() error {
	return e.Cause
}

// LoadDir reads, strictly parses, and validates all *.yaml, *.yml, and *.json harness manifests
// in dir. It rejects symlinks escaping dir, files exceeding MaxHarnessManifestBytes, unknown
// fields, invalid schemas, and duplicate IDs within the directory.
func LoadDir(dir string) ([]HarnessManifest, error) {
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, &LoadError{File: dir, Cause: err}
	}
	realDir, err = filepath.Abs(realDir)
	if err != nil {
		return nil, &LoadError{File: dir, Cause: err}
	}
	info, err := os.Stat(realDir)
	if err != nil {
		return nil, &LoadError{File: dir, Cause: err}
	}
	if !info.IsDir() {
		return nil, &LoadError{File: dir, Cause: errors.New("path is not a directory")}
	}

	entries, err := os.ReadDir(realDir)
	if err != nil {
		return nil, &LoadError{File: dir, Cause: err}
	}

	seen := make(map[string]string)
	var out []HarnessManifest
	for _, entry := range entries {
		name := entry.Name()
		ext := strings.ToLower(filepath.Ext(name))
		if ext != ".yaml" && ext != ".yml" && ext != ".json" {
			continue
		}
		if entry.IsDir() {
			continue
		}

		entryPath := filepath.Join(realDir, name)
		realPath, err := filepath.EvalSymlinks(entryPath)
		if err != nil {
			return nil, &LoadError{File: entryPath, Cause: fmt.Errorf("%w: %v", ErrSymlinkEscape, err)}
		}
		realPath, err = filepath.Abs(realPath)
		if err != nil {
			return nil, &LoadError{File: entryPath, Cause: err}
		}
		if err := ensureContained(realDir, realPath, false); err != nil {
			return nil, &LoadError{File: entryPath, Cause: fmt.Errorf("%w: %s resolves outside %s", ErrSymlinkEscape, name, dir)}
		}

		m, err := LoadHarnessFile(realPath)
		if err != nil {
			return nil, err
		}
		if prev, dup := seen[m.ID]; dup {
			return nil, &LoadError{
				File:  entryPath,
				ID:    m.ID,
				Cause: fmt.Errorf("%w: already defined in %s", ErrDuplicateID, prev),
			}
		}
		seen[m.ID] = entryPath
		out = append(out, m)
	}
	return out, nil
}

// LoadHarnessFile reads, strictly parses (rejecting unknown fields), and validates a single
// YAML or JSON harness manifest file.
func LoadHarnessFile(path string) (HarnessManifest, error) {
	info, err := os.Stat(path)
	if err != nil {
		return HarnessManifest{}, &LoadError{File: path, Cause: err}
	}
	if !info.Mode().IsRegular() {
		return HarnessManifest{}, &LoadError{File: path, Cause: errors.New("not a regular file")}
	}
	if info.Size() > MaxHarnessManifestBytes {
		return HarnessManifest{}, &LoadError{
			File:  path,
			Cause: fmt.Errorf("%w: %d bytes > %d limit", ErrFileTooLarge, info.Size(), MaxHarnessManifestBytes),
		}
	}

	f, err := os.Open(path)
	if err != nil {
		return HarnessManifest{}, &LoadError{File: path, Cause: err}
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, MaxHarnessManifestBytes+1))
	if err != nil {
		return HarnessManifest{}, &LoadError{File: path, Cause: err}
	}
	if len(data) > MaxHarnessManifestBytes {
		return HarnessManifest{}, &LoadError{
			File:  path,
			Cause: fmt.Errorf("%w: exceeds %d bytes", ErrFileTooLarge, MaxHarnessManifestBytes),
		}
	}

	var m HarnessManifest
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".json":
		if err := decodeStrictJSON(data, &m); err != nil {
			return HarnessManifest{}, &LoadError{File: path, Cause: err}
		}
	case ".yaml", ".yml":
		if err := decodeStrictYAML(data, &m); err != nil {
			return HarnessManifest{}, &LoadError{File: path, Cause: err}
		}
	default:
		return HarnessManifest{}, &LoadError{File: path, Cause: fmt.Errorf("unsupported file extension %q", ext)}
	}

	m.Source = path
	if err := m.Validate(); err != nil {
		return HarnessManifest{}, &LoadError{File: path, ID: m.ID, Cause: err}
	}
	return m, nil
}

func decodeStrictYAML(data []byte, out *HarnessManifest) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(out); err != nil {
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("%w: empty YAML document", ErrInvalidSchema)
		}
		return fmt.Errorf("%w: %v", ErrInvalidSchema, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("%w: multiple YAML documents are not allowed", ErrInvalidSchema)
	}
	return nil
}

func decodeStrictJSON(data []byte, out *HarnessManifest) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidSchema, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("%w: trailing data after JSON object", ErrInvalidSchema)
	}
	return nil
}

// RegistryOption configures a Registry.
type RegistryOption func(*Registry)

// WithAllowOverride controls whether external or subsequent manifests may replace an existing
// manifest with the same ID (such as overriding a built-in manifest). Defaults to true.
func WithAllowOverride(allow bool) RegistryOption {
	return func(r *Registry) {
		r.allowOverride = allow
	}
}

// Registry stores validated HarnessManifest entries and supports concurrent read access.
type Registry struct {
	mu            sync.RWMutex
	allowOverride bool
	manifests     map[string]HarnessManifest
}

// NewRegistry creates a Registry preloaded with all built-in harnesses.
func NewRegistry(opts ...RegistryOption) *Registry {
	r := &Registry{
		allowOverride: true,
		manifests:     make(map[string]HarnessManifest, len(builtinHarnesses)),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	for _, m := range Builtins() {
		r.manifests[m.ID] = m
	}
	return r
}

// Register validates and adds a single manifest to the registry.
func (r *Registry) Register(m HarnessManifest) error {
	if err := m.Validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.allowOverride {
		if _, exists := r.manifests[m.ID]; exists {
			return fmt.Errorf("%w: harness %q already registered", ErrOverrideDenied, m.ID)
		}
	}
	r.manifests[m.ID] = m.Clone()
	return nil
}

// LoadDir loads all manifests from dir atomically: if any file fails validation or violates
// override policy, the registry remains unchanged.
func (r *Registry) LoadDir(dir string) error {
	loaded, err := LoadDir(dir)
	if err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.allowOverride {
		for _, m := range loaded {
			if _, exists := r.manifests[m.ID]; exists {
				return &LoadError{
					File:  m.Source,
					ID:    m.ID,
					Cause: fmt.Errorf("%w: harness %q already registered", ErrOverrideDenied, m.ID),
				}
			}
		}
	}
	for _, m := range loaded {
		r.manifests[m.ID] = m.Clone()
	}
	return nil
}

// Get returns a deep copy of the manifest with the given ID, if present.
func (r *Registry) Get(id string) (HarnessManifest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m, ok := r.manifests[id]
	if !ok {
		return HarnessManifest{}, false
	}
	return m.Clone(), true
}

// List returns deep copies of all registered manifests sorted by ID.
func (r *Registry) List() []HarnessManifest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, len(r.manifests))
	for id := range r.manifests {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]HarnessManifest, len(ids))
	for i, id := range ids {
		out[i] = r.manifests[id].Clone()
	}
	return out
}

// Len returns the number of registered manifests.
func (r *Registry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.manifests)
}
