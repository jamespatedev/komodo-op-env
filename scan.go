package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Usage is how a compose file uses a variable, merged over all its
// occurrences.
type Usage struct {
	// Required: at least one occurrence has no default and isn't nested
	// in another variable's default (${VAR}, $VAR, ${VAR:?msg}). Compose
	// would interpolate an empty string or fail, so the tool insists on a
	// value.
	Required bool
	// Env: referenced by interpolation (or a secret's `environment:`), so
	// it belongs in the env file.
	Env bool
	// Files: secret files to write with this field's value, relative to
	// the working directory.
	Files []string
}

// Plan is what a stack's compose files need.
type Plan struct {
	Vars map[string]*Usage
}

func (p *Plan) use(name string) *Usage {
	u := p.Vars[name]
	if u == nil {
		u = &Usage{}
		p.Vars[name] = u
	}
	return u
}

// Names returns the variable names, sorted.
func (p *Plan) Names() []string {
	names := make([]string, 0, len(p.Vars))
	for n := range p.Vars {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// scanCompose reads the compose files (relative to dir) and works out the
// variables they use and the secret files they expect under
// secrets/<stack>/. Relative secret paths resolve against the first file's
// directory, the compose project directory.
func scanCompose(dir, stack string, files []string) (*Plan, error) {
	plan := &Plan{Vars: map[string]*Usage{}}
	if len(files) == 0 {
		return nil, fmt.Errorf("no compose files given")
	}
	projectDir := filepath.Dir(files[0])
	secretDir := filepath.Join(projectDir, "secrets", stack)
	for _, f := range files {
		data, err := os.ReadFile(inDir(dir, f))
		if err != nil {
			return nil, fmt.Errorf("reading compose file: %w", err)
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return nil, fmt.Errorf("parsing compose file %s: %w", f, err)
		}
		if len(doc.Content) == 0 {
			continue
		}
		root := doc.Content[0]
		walkScalars(root, func(s string) {
			for _, r := range scanRefs(s) {
				u := plan.use(r.Name)
				u.Env = true
				u.Required = u.Required || r.Required
			}
		})
		if err := scanSecrets(root, f, projectDir, secretDir, plan); err != nil {
			return nil, err
		}
	}
	return plan, nil
}

// scanSecrets handles the top-level `secrets:` map: a `file:` under
// secrets/<stack>/ is a secret file named after its field, and an
// `environment: VAR` source needs VAR in the env file.
func scanSecrets(root *yaml.Node, file, projectDir, secretDir string, plan *Plan) error {
	secrets := mapValue(root, "secrets")
	if secrets == nil || secrets.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(secrets.Content); i += 2 {
		name, entry := secrets.Content[i].Value, secrets.Content[i+1]
		if entry.Kind != yaml.MappingNode {
			continue
		}
		if env := mapValue(entry, "environment"); env != nil && env.Kind == yaml.ScalarNode && validName(env.Value) {
			u := plan.use(env.Value)
			u.Env = true
			u.Required = true
		}
		fileNode := mapValue(entry, "file")
		if fileNode == nil || fileNode.Kind != yaml.ScalarNode || strings.Contains(fileNode.Value, "$") {
			continue
		}
		p := fileNode.Value
		if filepath.IsAbs(p) {
			continue
		}
		p = filepath.Join(projectDir, p)
		if filepath.Dir(p) != secretDir {
			continue
		}
		field := filepath.Base(p)
		if field == "." || field == ".." || field == "" {
			return fmt.Errorf("%s: secret %q: bad file name", file, name)
		}
		u := plan.use(field)
		u.Required = true
		if !contains(u.Files, p) {
			u.Files = append(u.Files, p)
		}
	}
	return nil
}

func mapValue(m *yaml.Node, key string) *yaml.Node {
	if m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// walkScalars calls fn for every scalar value (not mapping keys: compose
// interpolates values only).
func walkScalars(n *yaml.Node, fn func(string)) {
	switch n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			walkScalars(c, fn)
		}
	case yaml.MappingNode:
		for i := 1; i < len(n.Content); i += 2 {
			walkScalars(n.Content[i], fn)
		}
	case yaml.ScalarNode:
		fn(n.Value)
	}
}

// Ref is one variable reference in a string.
type Ref struct {
	Name     string
	Required bool
}

// scanRefs finds compose interpolation references in s: $VAR, ${VAR},
// ${VAR:-default}, ${VAR-default}, ${VAR:?err}, ${VAR?err}, ${VAR:+alt},
// ${VAR+alt}. "$$" is a literal dollar. References inside another
// reference's default, alternative or error text are only used
// conditionally, so they're never required.
func scanRefs(s string) []Ref {
	var refs []Ref
	scanRefsInto(s, true, &refs)
	return refs
}

func scanRefsInto(s string, top bool, refs *[]Ref) {
	for i := 0; i < len(s); i++ {
		if s[i] != '$' || i+1 >= len(s) {
			continue
		}
		next := s[i+1]
		switch {
		case next == '$':
			i++ // escaped
		case next == '{':
			end := closingBrace(s, i+2)
			if end < 0 {
				return // unterminated: compose rejects it
			}
			body := s[i+2 : end]
			n := nameLen(body)
			if n > 0 {
				name, rest := body[:n], body[n:]
				required := top
				switch {
				case rest == "":
				case strings.HasPrefix(rest, ":?"), strings.HasPrefix(rest, "?"):
					scanRefsInto(strings.TrimLeft(rest, ":?"), false, refs)
				case strings.HasPrefix(rest, ":-"), strings.HasPrefix(rest, "-"),
					strings.HasPrefix(rest, ":+"), strings.HasPrefix(rest, "+"):
					required = false
					scanRefsInto(rest[strings.IndexAny(rest, "-+")+1:], false, refs)
				default:
					n = 0 // invalid modifier; compose rejects it
				}
				if n > 0 {
					*refs = append(*refs, Ref{Name: name, Required: required})
				}
			}
			i = end
		default:
			n := nameLen(s[i+1:])
			if n > 0 {
				*refs = append(*refs, Ref{Name: s[i+1 : i+1+n], Required: top})
				i += n
			}
		}
	}
}

// closingBrace returns the index of the '}' closing a "${" whose body
// starts at start, allowing nested "${...}".
func closingBrace(s string, start int) int {
	depth := 1
	for j := start; j < len(s); j++ {
		switch {
		case s[j] == '$' && j+1 < len(s) && s[j+1] == '{':
			depth++
			j++
		case s[j] == '}':
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

// nameLen is the length of the variable name at the start of s.
func nameLen(s string) int {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || i > 0 && c >= '0' && c <= '9' {
			continue
		}
		return i
	}
	return len(s)
}

// inDir resolves p against dir unless it's absolute.
func inDir(dir, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(dir, p)
}

func validName(s string) bool { return s != "" && nameLen(s) == len(s) }

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
