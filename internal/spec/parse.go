package spec

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/omriariav/xcli/internal/xapi"
)

type rawSpec struct {
	Info struct {
		Version string `json:"version"`
	} `json:"info"`
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Parameters      map[string]rawParam        `json:"parameters"`
		Schemas         map[string]json.RawMessage `json:"schemas"`
		RequestBodies   map[string]rawBody         `json:"requestBodies"`
		Responses       map[string]rawResponse     `json:"responses"`
		SecuritySchemes map[string]struct {
			Type  string `json:"type"`
			Flows map[string]struct {
				AuthorizationURL string            `json:"authorizationUrl"`
				TokenURL         string            `json:"tokenUrl"`
				Scopes           map[string]string `json:"scopes"`
			} `json:"flows"`
		} `json:"securitySchemes"`
	} `json:"components"`
}

type rawParam struct {
	Ref         string     `json:"$ref"`
	Name        string     `json:"name"`
	In          string     `json:"in"`
	Required    bool       `json:"required"`
	Description string     `json:"description"`
	Schema      *rawSchema `json:"schema"`
}

type rawSchema struct {
	Ref         string     `json:"$ref"`
	Type        string     `json:"type"`
	Enum        []any      `json:"enum"`
	Items       *rawSchema `json:"items"`
	Default     any        `json:"default"`
	Minimum     *float64   `json:"minimum"`
	Maximum     *float64   `json:"maximum"`
	Description string     `json:"description"`
}

type rawMedia struct {
	Schema *rawSchema `json:"schema"`
}

type rawBody struct {
	Ref      string              `json:"$ref"`
	Required bool                `json:"required"`
	Content  map[string]rawMedia `json:"content"`
}

type rawResponse struct {
	Ref     string              `json:"$ref"`
	Content map[string]rawMedia `json:"content"`
}

type rawOp struct {
	OperationID string                 `json:"operationId"`
	Tags        []string               `json:"tags"`
	Summary     string                 `json:"summary"`
	Description string                 `json:"description"`
	Parameters  []rawParam             `json:"parameters"`
	RequestBody *rawBody               `json:"requestBody"`
	Responses   map[string]rawResponse `json:"responses"`
	Security    *[]map[string][]string `json:"security"`
	Streaming   bool                   `json:"x-twitter-streaming"`
}

var httpMethods = map[string]bool{
	"get": true, "put": true, "post": true, "delete": true,
	"patch": true, "head": true, "options": true, "trace": true,
}

// Parse builds a Registry from the spec JSON (not gzipped; see Decompress).
// source is recorded for Registry.Source.
func Parse(data []byte, source string) (*Registry, error) {
	var rs rawSpec
	if err := json.Unmarshal(data, &rs); err != nil {
		return nil, fmt.Errorf("parse openapi: %w", err)
	}
	if len(rs.Paths) == 0 {
		return nil, fmt.Errorf("parse openapi: no paths")
	}
	schemas := make(map[string][]byte, len(rs.Components.Schemas))
	for k, v := range rs.Components.Schemas {
		schemas[k] = v
	}
	r := &Registry{version: rs.Info.Version, source: source, schemas: schemas}
	p := parser{rs: &rs}

	paths := make([]string, 0, len(rs.Paths))
	for k := range rs.Paths {
		paths = append(paths, k)
	}
	sort.Strings(paths)
	seen := map[string]bool{}
	for _, path := range paths {
		item := rs.Paths[path]
		var shared []rawParam
		if raw, ok := item["parameters"]; ok {
			if err := json.Unmarshal(raw, &shared); err != nil {
				return nil, fmt.Errorf("%s: parameters: %w", path, err)
			}
		}
		for m, raw := range item {
			if !httpMethods[m] {
				continue
			}
			var ro rawOp
			if err := json.Unmarshal(raw, &ro); err != nil {
				return nil, fmt.Errorf("%s %s: %w", m, path, err)
			}
			op, err := p.operation(strings.ToUpper(m), path, &ro, shared)
			if err != nil {
				return nil, err
			}
			if seen[op.ID] {
				return nil, fmt.Errorf("duplicate operationId %q", op.ID)
			}
			seen[op.ID] = true
			r.ops = append(r.ops, op)
		}
	}
	sort.Slice(r.ops, func(i, j int) bool {
		a, b := r.ops[i], r.ops[j]
		if a.Group != b.Group {
			return a.Group < b.Group
		}
		return a.Command < b.Command
	})

	if s, ok := rs.Components.SecuritySchemes["OAuth2UserToken"]; ok {
		for _, f := range s.Flows {
			if f.AuthorizationURL != "" {
				r.authURL, r.tokenURL = f.AuthorizationURL, f.TokenURL
				for sc := range f.Scopes {
					r.scopes = append(r.scopes, sc)
				}
				break
			}
		}
		sort.Strings(r.scopes)
	}
	r.index()
	return r, nil
}

type parser struct{ rs *rawSpec }

func (p parser) operation(method, path string, ro *rawOp, shared []rawParam) (*Operation, error) {
	if ro.OperationID == "" {
		return nil, fmt.Errorf("%s %s: missing operationId", method, path)
	}
	op := &Operation{
		ID:          ro.OperationID,
		Method:      method,
		Path:        path,
		Tags:        ro.Tags,
		Summary:     strings.TrimSpace(ro.Summary),
		Description: strings.TrimSpace(ro.Description),
		Streaming:   ro.Streaming,
		Mutating:    method != "GET",
		Command:     Kebab(ro.OperationID),
		Group:       "general",
	}
	if len(ro.Tags) > 0 && Kebab(ro.Tags[0]) != "" {
		op.Group = Kebab(ro.Tags[0])
	}

	// Operation parameters override path-level ones with the same name+in.
	merged := map[string]bool{}
	var params []rawParam
	for _, rp := range ro.Parameters {
		rp = p.param(rp)
		merged[rp.In+":"+rp.Name] = true
		params = append(params, rp)
	}
	for _, rp := range shared {
		rp = p.param(rp)
		if !merged[rp.In+":"+rp.Name] {
			params = append(params, rp)
		}
	}
	for _, rp := range params {
		if rp.In != "path" && rp.In != "query" {
			continue // headers and cookies are not exposed as flags
		}
		prm := Param{Name: rp.Name, In: rp.In, Required: rp.Required || rp.In == "path", Description: oneLine(rp.Description)}
		if rp.Schema != nil {
			sc := rp.Schema
			if sc.Ref != "" {
				prm.SchemaRef = refName(sc.Ref)
				sc = p.schema(sc)
			}
			prm.Type = sc.Type
			prm.Enum = strs(sc.Enum)
			prm.Default = sc.Default
			prm.Minimum, prm.Maximum = sc.Minimum, sc.Maximum
			if sc.Items != nil {
				it := p.schema(sc.Items)
				prm.ItemsEnum = strs(it.Enum)
			}
			if prm.Description == "" {
				prm.Description = oneLine(sc.Description)
			}
		}
		if prm.Type == "" {
			prm.Type = "string"
		}
		op.Params = append(op.Params, prm)
		switch rp.Name {
		case "pagination_token":
			op.PageParam = "pagination_token"
		case "next_token":
			if op.PageParam == "" {
				op.PageParam = "next_token"
			}
		}
	}
	assignFlags(op.Params)

	if ro.RequestBody != nil {
		rb := *ro.RequestBody
		if rb.Ref != "" {
			rb = p.rs.Components.RequestBodies[refName(rb.Ref)]
		}
		b := &Body{Required: rb.Required}
		for ct, media := range rb.Content {
			b.ContentTypes = append(b.ContentTypes, ct)
			if media.Schema != nil && media.Schema.Ref != "" && (b.SchemaRef == "" || ct == "application/json") {
				b.SchemaRef = refName(media.Schema.Ref)
			}
		}
		sort.Slice(b.ContentTypes, func(i, j int) bool {
			ci, cj := b.ContentTypes[i] == "application/json", b.ContentTypes[j] == "application/json"
			if ci != cj {
				return ci
			}
			return b.ContentTypes[i] < b.ContentTypes[j]
		})
		op.Body = b
	}

	codes := make([]string, 0, len(ro.Responses))
	for c := range ro.Responses {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	for _, code := range codes {
		if !strings.HasPrefix(code, "2") {
			continue
		}
		resp := ro.Responses[code]
		if resp.Ref != "" {
			resp = p.rs.Components.Responses[refName(resp.Ref)]
		}
		if len(resp.Content) == 0 {
			continue
		}
		jsonish := false
		for ct, media := range resp.Content {
			if isJSONType(ct) {
				jsonish = true
				if op.ResponseRef == "" && media.Schema != nil && media.Schema.Ref != "" {
					op.ResponseRef = refName(media.Schema.Ref)
				}
			}
		}
		if !jsonish {
			op.Binary = true
		}
		break
	}

	op.Schemes, op.Scopes = security(ro.Security)
	return op, nil
}

// security maps the spec's requirement list to xcli schemes, in the fixed
// order oauth1, oauth2, bearer, plus the union of OAuth 2.0 scopes. No
// security at all means the operation needs no credentials: [none].
func security(sec *[]map[string][]string) ([]xapi.Scheme, []string) {
	if sec == nil || len(*sec) == 0 {
		return []xapi.Scheme{xapi.None}, nil
	}
	has := map[xapi.Scheme]bool{}
	var scopes []string
	seen := map[string]bool{}
	for _, req := range *sec {
		if len(req) == 0 {
			has[xapi.None] = true
		}
		for name, sc := range req {
			switch name {
			case "UserToken":
				has[xapi.OAuth1] = true
			case "OAuth2UserToken":
				has[xapi.OAuth2] = true
				for _, s := range sc {
					if !seen[s] {
						seen[s] = true
						scopes = append(scopes, s)
					}
				}
			case "BearerToken":
				has[xapi.Bearer] = true
			}
		}
	}
	var out []xapi.Scheme
	for _, s := range []xapi.Scheme{xapi.OAuth1, xapi.OAuth2, xapi.Bearer, xapi.None} {
		if has[s] {
			out = append(out, s)
		}
	}
	sort.Strings(scopes)
	return out, scopes
}

func (p parser) param(rp rawParam) rawParam {
	for i := 0; rp.Ref != "" && i < 10; i++ {
		rp = p.rs.Components.Parameters[refName(rp.Ref)]
	}
	return rp
}

// schema follows $ref chains through components.schemas.
func (p parser) schema(sc *rawSchema) *rawSchema {
	for i := 0; sc != nil && sc.Ref != "" && i < 10; i++ {
		raw, ok := p.rs.Components.Schemas[refName(sc.Ref)]
		if !ok {
			return &rawSchema{}
		}
		var next rawSchema
		if err := json.Unmarshal(raw, &next); err != nil {
			return &rawSchema{}
		}
		sc = &next
	}
	if sc == nil {
		return &rawSchema{}
	}
	return sc
}

func refName(ref string) string {
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		return ref[i+1:]
	}
	return ref
}

func strs(vs []any) []string {
	if len(vs) == 0 {
		return nil
	}
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		switch t := v.(type) {
		case string:
			out = append(out, t)
		case float64:
			out = append(out, strconv.FormatFloat(t, 'f', -1, 64))
		default:
			out = append(out, fmt.Sprint(t))
		}
	}
	return out
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func isJSONType(ct string) bool {
	return ct == "application/json" || strings.HasSuffix(ct, "+json")
}
