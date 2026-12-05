package spec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/omriariav/xcli/internal/xerr"
)

// Schema returns the component schema ref ("UserId" or
// "#/components/schemas/UserId") with nested $refs inlined up to depth
// levels. A $ref left unexpanded (too deep, or a cycle) stays as
// {"$ref": "Name"}.
func (r *Registry) Schema(ref string, depth int) (any, error) {
	name := refName(ref)
	if _, ok := r.schemas[name]; !ok {
		return nil, xerr.Usagef("unknown schema %q", name)
	}
	return r.expand(name, depth, map[string]bool{})
}

// SchemaNames lists every component schema, sorted.
func (r *Registry) SchemaNames() []string {
	out := make([]string, 0, len(r.schemas))
	for k := range r.schemas {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (r *Registry) expand(name string, depth int, stack map[string]bool) (any, error) {
	raw, ok := r.schemas[name]
	if !ok || depth < 0 || stack[name] {
		return map[string]any{"$ref": name}, nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("schema %s: %w", name, err)
	}
	stack[name] = true
	defer delete(stack, name)
	return r.walk(v, depth, stack)
}

func (r *Registry) walk(v any, depth int, stack map[string]bool) (any, error) {
	switch t := v.(type) {
	case map[string]any:
		if ref, ok := t["$ref"].(string); ok && strings.HasPrefix(ref, "#/components/schemas/") {
			return r.expand(refName(ref), depth-1, stack)
		}
		out := make(map[string]any, len(t))
		for k, val := range t {
			w, err := r.walk(val, depth, stack)
			if err != nil {
				return nil, err
			}
			out[k] = w
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			w, err := r.walk(val, depth, stack)
			if err != nil {
				return nil, err
			}
			out[i] = w
		}
		return out, nil
	default:
		return v, nil
	}
}

// Normalize compacts spec JSON so the stored form does not depend on the
// whitespace the server sent.
func Normalize(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, data); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
