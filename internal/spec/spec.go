// Package spec loads X's OpenAPI document and turns it into a Registry of
// operations, the single source the generic CLI layer is generated from.
package spec

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

//go:generate go run ./gen -in ${XCLI_SPEC_SRC} -out openapi.json.gz

//go:embed openapi.json.gz
var embeddedGz []byte

// SpecURL is where `xcli spec update` downloads the spec from.
const SpecURL = "https://api.x.com/2/openapi.json"

// Param is one path or query parameter.
type Param struct {
	Name, In        string // In: "path" | "query"
	Required        bool
	Type            string // string | integer | boolean | array | number
	Enum, ItemsEnum []string
	Description     string
	Default         any
	Minimum         *float64
	Maximum         *float64
	SchemaRef       string // e.g. "UserId", "PostId"
	Flag            string // CLI flag name, e.g. "max-results"
}

// Body describes an operation's request body.
type Body struct {
	Required     bool
	ContentTypes []string // application/json first when present
	SchemaRef    string
}

// Operation is one API operation.
type Operation struct {
	ID, Method, Path     string
	Tags                 []string
	Summary, Description string
	Params               []Param
	Body                 *Body
	Schemes              []xapi.Scheme // in the order oauth1, oauth2, bearer; [none] when the spec lists no security
	Scopes               []string
	Streaming            bool
	Binary               bool
	Mutating             bool
	Group, Command       string // "users", "get-users-bookmarks"
	PageParam            string // "pagination_token" | "next_token" | ""
	ResponseRef          string // schema of the 2xx JSON response, when named
}

// Param returns the parameter called name (spec name or flag name).
func (o *Operation) Param(name string) *Param {
	for i := range o.Params {
		if o.Params[i].Name == name {
			return &o.Params[i]
		}
	}
	for i := range o.Params {
		if o.Params[i].Flag == name {
			return &o.Params[i]
		}
	}
	return nil
}

// HasContentType reports whether the body accepts ct.
func (o *Operation) HasContentType(ct string) bool {
	if o.Body == nil {
		return false
	}
	for _, c := range o.Body.ContentTypes {
		if c == ct {
			return true
		}
	}
	return false
}

// Registry is the parsed spec.
type Registry struct {
	version  string
	source   string
	ops      []*Operation
	byKey    map[string]*Operation
	groups   []string
	authURL  string
	tokenURL string
	scopes   []string
	schemas  map[string][]byte // raw component schemas, resolved on demand
}

// Version is the spec's info.version.
func (r *Registry) Version() string { return r.version }

// Source says where the spec was loaded from: "embedded", or a file path.
func (r *Registry) Source() string { return r.source }

// Operations returns every operation, sorted by group then command.
func (r *Registry) Operations() []*Operation { return r.ops }

// Groups returns the sorted, distinct group names.
func (r *Registry) Groups() []string { return r.groups }

// Security returns the OAuth 2.0 authorization and token URLs and every
// scope the spec defines (sorted).
func (r *Registry) Security() (authorizeURL, tokenURL string, scopes []string) {
	return r.authURL, r.tokenURL, append([]string(nil), r.scopes...)
}

// Get finds an operation by operationId, case-insensitive operationId, or
// kebab-case command name. An unknown name is a usage error that lists the
// closest matches.
func (r *Registry) Get(name string) (*Operation, error) {
	if op := r.byKey[name]; op != nil {
		return op, nil
	}
	if op := r.byKey[strings.ToLower(name)]; op != nil {
		return op, nil
	}
	if op := r.byKey[Kebab(name)]; op != nil {
		return op, nil
	}
	e := xerr.Usagef("unknown operation %q (list them with: xcli ops --search TEXT)", name)
	if m := r.closest(name, 5); len(m) > 0 {
		e = e.With("did_you_mean", m)
	}
	return nil, e
}

func (r *Registry) closest(name string, n int) []string {
	q := strings.ToLower(Kebab(name))
	type cand struct {
		id string
		d  int
	}
	var cs []cand
	for _, op := range r.ops {
		d := levenshtein(q, op.Command)
		if strings.Contains(op.Command, q) || strings.Contains(q, op.Command) {
			d = min(d, 2)
		}
		if d <= max(3, len(q)/3) {
			cs = append(cs, cand{op.ID, d})
		}
	}
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].d != cs[j].d {
			return cs[i].d < cs[j].d
		}
		return cs[i].id < cs[j].id
	})
	var out []string
	for i := 0; i < len(cs) && i < n; i++ {
		out = append(out, cs[i].id)
	}
	return out
}

// Find returns the operation whose method and path template match a
// concrete path, or nil. A query string and a scheme+host prefix are
// ignored. When several templates match, the one with a literal segment at
// the first position where they differ wins, so "/2/tweets/search/recent"
// beats "/2/tweets/{id}/..." and "/2/users/me" beats "/2/users/{id}".
func (r *Registry) Find(method, path string) *Operation {
	method = strings.ToUpper(method)
	if i := strings.Index(path, "://"); i >= 0 {
		rest := path[i+3:]
		if j := strings.Index(rest, "/"); j >= 0 {
			path = rest[j:]
		} else {
			path = "/"
		}
	}
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	segs := splitPath(path)
	var best *Operation
	var bestScore []bool
	for _, op := range r.ops {
		if op.Method != method {
			continue
		}
		tsegs := splitPath(op.Path)
		if len(tsegs) != len(segs) {
			continue
		}
		score := make([]bool, len(segs))
		ok := true
		for i, t := range tsegs {
			if isParamSeg(t) {
				if segs[i] == "" {
					ok = false
					break
				}
				continue
			}
			if t != segs[i] {
				ok = false
				break
			}
			score[i] = true
		}
		if !ok {
			continue
		}
		if best == nil || betterMatch(score, bestScore) {
			best, bestScore = op, score
		}
	}
	return best
}

func betterMatch(a, b []bool) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i]
		}
	}
	return false
}

func splitPath(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func isParamSeg(s string) bool {
	return strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}")
}

var (
	embeddedOnce sync.Once
	embeddedReg  *Registry
	embeddedErr  error

	loadOnce sync.Once
	loadReg  *Registry
	loadErr  error
)

// Embedded returns the registry parsed from the snapshot compiled into the
// binary. Parsed once per process.
func Embedded() (*Registry, error) {
	embeddedOnce.Do(func() {
		data, err := Decompress(embeddedGz)
		if err != nil {
			embeddedErr = err
			return
		}
		embeddedReg, embeddedErr = Parse(data, "embedded")
	})
	return embeddedReg, embeddedErr
}

// EmbeddedBytes returns the compressed snapshot compiled into the binary.
func EmbeddedBytes() []byte { return embeddedGz }

// Home is xcli's state directory: $XCLI_HOME, else ~/.config/xcli.
func Home() string {
	if h := os.Getenv("XCLI_HOME"); h != "" {
		return h
	}
	if d, err := os.UserHomeDir(); err == nil {
		return filepath.Join(d, ".config", "xcli")
	}
	return filepath.Join(os.TempDir(), "xcli")
}

// UserSpecPath is where `xcli spec update` stores a downloaded spec.
func UserSpecPath() string {
	return filepath.Join(Home(), "spec", "openapi.json.gz")
}

// Load returns the active registry, parsed once per process, from the
// first source that exists: $XCLI_SPEC (.json or .json.gz), then
// $XCLI_HOME/spec/openapi.json.gz, then the embedded snapshot.
func Load() (*Registry, error) {
	loadOnce.Do(func() { loadReg, loadErr = loadActive() })
	return loadReg, loadErr
}

func loadActive() (*Registry, error) {
	if p := os.Getenv("XCLI_SPEC"); p != "" {
		return LoadFile(p)
	}
	p := UserSpecPath()
	if _, err := os.Stat(p); err == nil {
		return LoadFile(p)
	}
	return Embedded()
}

// LoadFile parses a spec file (.json or .json.gz).
func LoadFile(path string) (*Registry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, xerr.Usagef("cannot read spec %s: %v", path, err)
	}
	data, err := Decompress(raw)
	if err != nil {
		return nil, xerr.Usagef("cannot read spec %s: %v", path, err)
	}
	r, err := Parse(data, path)
	if err != nil {
		return nil, xerr.Usagef("invalid spec %s: %v (delete it, or run: xcli spec update)", path, err)
	}
	return r, nil
}

func (r *Registry) index() {
	r.byKey = make(map[string]*Operation, len(r.ops)*3)
	groups := map[string]bool{}
	for _, op := range r.ops {
		groups[op.Group] = true
	}
	for _, op := range r.ops {
		r.byKey[op.ID] = op
	}
	for _, op := range r.ops {
		if _, ok := r.byKey[strings.ToLower(op.ID)]; !ok {
			r.byKey[strings.ToLower(op.ID)] = op
		}
		if _, ok := r.byKey[op.Command]; !ok {
			r.byKey[op.Command] = op
		}
	}
	r.groups = r.groups[:0]
	for g := range groups {
		r.groups = append(r.groups, g)
	}
	sort.Strings(r.groups)
}

// String is used in error messages.
func (o *Operation) String() string {
	return fmt.Sprintf("%s (%s %s)", o.ID, o.Method, o.Path)
}
