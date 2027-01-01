package config

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dlclark/regexp2"
	js "github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"go.yaml.in/yaml/v3"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
)

//go:generate cp ../safe.schema.json schema.json
//go:embed schema.json
var schema []byte

type pattern struct{ *regexp2.Regexp }

func (p pattern) MatchString(s string) bool { ok, e := p.Regexp.MatchString(s); return ok && e == nil }
func compile() (*js.Schema, error) {
	c := js.NewCompiler()
	c.UseRegexpEngine(func(s string) (js.Regexp, error) {
		p, e := regexp2.Compile(s, regexp2.ECMAScript)
		if e != nil {
			return nil, e
		}
		p.MatchTimeout = time.Second
		return pattern{p}, nil
	})
	var doc any
	if err := json.Unmarshal(schema, &doc); err != nil {
		return nil, err
	}
	const uri = "https://safe.local/config.json"
	if err := c.AddResource(uri, doc); err != nil {
		return nil, err
	}
	return c.Compile(uri)
}

type loader struct {
	schema *js.Schema
	seen   map[string]bool
	loc    map[string]string
	values map[string]any
}

func Load(file string) (*Config, error)         { return load(file, false) }
func LoadRecovery(file string) (*Config, error) { return load(file, true) }
func load(file string, recovery bool) (*Config, error) {
	sc, err := compile()
	if err != nil {
		return nil, err
	}
	l := loader{sc, map[string]bool{}, map[string]string{}, map[string]any{}}
	if err = l.read(file, true); err != nil {
		return nil, err
	}
	// Keep the original YAML intact for recovery. The public Go Source.To
	// remains a string for existing callers.
	original, err := yaml.Marshal(l.values)
	if err != nil {
		return nil, err
	}
	c, err := decodePlan(l.values, original)
	if err != nil {
		return nil, err
	}
	if c.Node == nil && (len(c.Stores) == 0 || (!recovery && len(c.Sources) == 0)) {
		return nil, fmt.Errorf("%s: missing stores or sources", file)
	}
	if err := c.Validate(); err != nil {
		path, _, _ := strings.Cut(err.Error(), ":")
		for path != "" {
			if p := l.loc[path]; p != "" {
				return nil, fmt.Errorf("%s: %w", p, err)
			}
			idx := strings.LastIndex(path, ".")
			if idx < 0 {
				break
			}
			path = path[:idx]
		}
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return c, nil
}

func decodePlan(values map[string]any, original []byte) (*Config, error) {
	parents := map[string]string{}
	sources, _ := values["sources"].(map[string]any)
	for k, item := range sources {
		m := item.(map[string]any)
		if p, ok := m["to"].(map[string]any); ok {
			parents[k] = p["parent"].(string)
			delete(m, "to")
		}
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	c.original = original
	for k, p := range parents {
		s := c.Sources[k]
		s.Parent = p
		c.Sources[k] = s
	}
	c.Defaults()
	return &c, nil
}

// RecoveryYAML returns the merged plan only if it still describes the
// effective configuration. Embedded callers can edit Config after Load.
func (c *Config) RecoveryYAML() ([]byte, error) {
	if len(c.original) == 0 || c.Node == nil && len(c.Sources) == 0 {
		return nil, errors.New("recovery requires a complete YAML plan from config.Load")
	}
	var values map[string]any
	if err := yaml.Unmarshal(c.original, &values); err != nil {
		return nil, err
	}
	original, err := decodePlan(values, c.original)
	if err != nil || !reflect.DeepEqual(original, c) {
		return nil, errors.New("recovery YAML is stale; load the updated plan with config.Load")
	}
	return c.YAML(), nil
}

// fs.Glob ignores I/O errors. Keep the first one so a partial match can
// never replace the complete inventory during reload.
type includeFS struct {
	fs.FS
	err error
}

func (f *includeFS) Stat(name string) (fs.FileInfo, error) {
	return fs.Stat(f.FS, name)
}

func (f *includeFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if f.err != nil {
		return nil, f.err
	}
	// Intermediate wildcards also match ordinary files. Skip those without
	// opening them, and follow directory symlinks as usual.
	info, err := f.Stat(name)
	var entries []fs.DirEntry
	if err == nil && info.IsDir() {
		entries, err = fs.ReadDir(f.FS, name)
	}
	f.err = err
	return entries, err
}

func (l *loader) read(file string, root bool) error {
	file, err := filepath.Abs(file)
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		return err
	}
	if l.seen[real] {
		return fmt.Errorf("%s: repeated include", file)
	}
	l.seen[real] = true
	f, err := os.Open(real)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := yaml.NewDecoder(f)
	var doc yaml.Node
	if err = dec.Decode(&doc); err != nil {
		return fmt.Errorf("%s: invalid YAML: %w", file, err)
	}
	if dec.Decode(new(yaml.Node)) != io.EOF {
		return fmt.Errorf("%s: expected one document", file)
	}
	loc := map[string]string{}
	keyNodes := map[string]*yaml.Node{}
	var visit func(*yaml.Node, string) error
	visit = func(n *yaml.Node, path string) error {
		at := fmt.Sprintf("%s:%d:%d", file, n.Line, n.Column)
		loc[path] = at
		if n.Kind == yaml.AliasNode || n.Tag == "!!null" || n.Tag == "!!merge" || n.Anchor != "" {
			return fmt.Errorf("%s: %s: alias, anchor or null", at, path)
		}
		if n.Kind == yaml.MappingNode {
			keys := map[string]bool{}
			for i := 0; i < len(n.Content); i += 2 {
				key := n.Content[i]
				k := key.Value
				if key.Tag != "!!str" || keys[k] {
					return fmt.Errorf("%s:%d:%d: %s: invalid or duplicate key %q", file, key.Line, key.Column, path, k)
				}
				keys[k] = true
				field := strings.TrimPrefix(path+"."+k, ".")
				keyNodes[field] = key
				if err := visit(n.Content[i+1], field); err != nil {
					return err
				}
			}
		} else {
			for i, m := range n.Content {
				if err := visit(m, fmt.Sprintf("%s.%d", path, i)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := visit(doc.Content[0], ""); err != nil {
		return err
	}
	var data map[string]any
	if err := doc.Decode(&data); err != nil {
		return fmt.Errorf("%s: invalid mapping", file)
	}
	if err = l.schema.Validate(data); err != nil {
		var ve *js.ValidationError
		if errors.As(err, &ve) {
			for len(ve.Causes) > 0 {
				child := ve.Causes[0]
				// propertyNames validates the key separately. Its instance path
				// can be reused by the validator for a later sibling, so use
				// the enclosing reference or the direct root property.
				if name, ok := child.ErrorKind.(*kind.PropertyNames); ok {
					parent := strings.Join(ve.InstanceLocation, ".")
					if parent == "" {
						_, path, _ := strings.Cut(child.SchemaURL, "#/properties/")
						parent, _, _ = strings.Cut(path, "/")
					}
					field := parent + "." + name.Property
					if key := keyNodes[field]; key != nil {
						return fmt.Errorf("%s:%d:%d: %s: invalid key", file, key.Line, key.Column, field)
					}
				}
				ve = child
			}
			k := strings.Join(ve.InstanceLocation, ".")
			if extra, ok := ve.ErrorKind.(*kind.AdditionalProperties); ok {
				field := strings.TrimPrefix(k+"."+slices.Min(extra.Properties), ".")
				if key := keyNodes[field]; key != nil {
					return fmt.Errorf("%s:%d:%d: %s: unknown key", file, key.Line, key.Column, field)
				}
			}
			return fmt.Errorf("%s: %s: invalid value (%T)", loc[k], k, ve.ErrorKind)
		}
		return fmt.Errorf("%s: invalid schema", file)
	}
	for k, v := range data {
		switch k {
		case "include":
		case "stores", "sources", "integrations":
			if l.values[k] == nil {
				l.values[k] = map[string]any{}
			}
			merged := l.values[k].(map[string]any)
			for name, item := range v.(map[string]any) {
				key := k + "." + name
				if _, exists := merged[name]; exists {
					return fmt.Errorf("%s: duplicate %s, first at %s", loc[key], key, l.loc[key])
				}
				merged[name] = item
			}
		default:
			if !root {
				return fmt.Errorf("%s: %s is root-only", loc[k], k)
			}
			l.values[k] = v
		}
	}
	for k, at := range loc {
		l.loc[k] = at
	}
	if list, ok := data["include"].([]any); ok {
		dir := filepath.Dir(file)
		for _, x := range list {
			pat := x.(string)
			tree := &includeFS{FS: os.DirFS(dir)}
			names, e := fs.Glob(tree, filepath.ToSlash(filepath.Clean(pat)))
			if len(names) == 0 && errors.Is(tree.err, fs.ErrNotExist) {
				return fmt.Errorf("%s: unmatched include %s: %w", file, pat, tree.err)
			}
			if tree.err != nil {
				return fmt.Errorf("%s: include %s: %w", file, pat, tree.err)
			}
			if e != nil || len(names) == 0 {
				return fmt.Errorf("%s: unmatched include %s", file, pat)
			}
			for _, name := range names {
				if e := l.read(filepath.Join(dir, name), false); e != nil {
					return e
				}
			}
		}
	}
	return nil
}
func SchemaMatches(b []byte) bool { return bytes.Equal(schema, b) }
func Inside(path, root string) bool {
	return root == "/" || path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/")
}
func Selected(name string, include, exclude []string, dir bool) bool {
	for _, p := range exclude {
		if Inside(name, p) {
			return false
		}
	}
	return len(include) == 0 || slices.ContainsFunc(include, func(p string) bool { return Inside(name, p) || dir && Inside(p, name) })
}
