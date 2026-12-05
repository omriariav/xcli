package spec

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

func embedded(t *testing.T) *Registry {
	t.Helper()
	r, err := Embedded()
	if err != nil {
		t.Fatalf("Embedded: %v", err)
	}
	return r
}

func TestEmbeddedSnapshot(t *testing.T) {
	r := embedded(t)
	if r.Version() != "2.175" {
		t.Errorf("version = %q, want 2.175", r.Version())
	}
	if n := len(r.Operations()); n != 276 {
		t.Errorf("operations = %d, want 276", n)
	}
	if r.Source() != "embedded" {
		t.Errorf("source = %q", r.Source())
	}
	kebab := regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	seen := map[string]bool{}
	for _, op := range r.Operations() {
		if !kebab.MatchString(op.Group) || !kebab.MatchString(op.Command) {
			t.Errorf("%s: group %q / command %q not kebab-case", op.ID, op.Group, op.Command)
		}
		key := op.Group + " " + op.Command
		if seen[key] {
			t.Errorf("duplicate command %q", key)
		}
		seen[key] = true
		if len(op.Schemes) == 0 {
			t.Errorf("%s: no schemes", op.ID)
		}
		if op.Mutating != (op.Method != "GET") {
			t.Errorf("%s: Mutating=%v for %s", op.ID, op.Mutating, op.Method)
		}
	}
}

// embeddedSHA256 is the SHA-256 of the decoded embedded spec (compact
// JSON). Update it when the snapshot is regenerated (make generate).
const embeddedSHA256 = "56e00218c4bdfb90dd0a61823b91c8d8f93fd11f0741b90a839d48ef50ae0890"

// The embedded file must be reproducible: gzip with a zero header (no
// mtime, name or comment) over compact JSON with a pinned content hash. The
// compressed bytes themselves are not compared: compress/flate output may
// change between Go releases, so the test stays toolchain-independent.
func TestEmbeddedIsReproducible(t *testing.T) {
	raw := EmbeddedBytes()
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("embedded openapi.json.gz is not gzip: %v", err)
	}
	if !zr.ModTime.IsZero() || zr.Name != "" || zr.Comment != "" || len(zr.Extra) != 0 {
		t.Errorf("gzip header not zero: mtime %v name %q comment %q extra %d bytes; regenerate with make generate",
			zr.ModTime, zr.Name, zr.Comment, len(zr.Extra))
	}
	data, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gzip body: %v", err)
	}
	if err := zr.Close(); err != nil {
		t.Fatalf("gzip trailer: %v", err)
	}
	if !json.Valid(data) {
		t.Fatal("embedded spec is not valid JSON")
	}
	norm, err := Normalize(data)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(norm, data) {
		t.Error("embedded spec is not compact JSON; regenerate with make generate")
	}
	if sum := fmt.Sprintf("%x", sha256.Sum256(data)); sum != embeddedSHA256 {
		t.Errorf("decoded spec sha256 %s, want %s (update embeddedSHA256 after make generate)", sum, embeddedSHA256)
	}
	// Compress round-trips and writes the same zero header.
	gz, err := Compress(data)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Decompress(gz)
	if err != nil || !bytes.Equal(back, data) {
		t.Errorf("Compress/Decompress round trip failed: %v", err)
	}
	if zr2, err := gzip.NewReader(bytes.NewReader(gz)); err != nil || !zr2.ModTime.IsZero() || zr2.Name != "" || zr2.Comment != "" {
		t.Errorf("Compress header not zero: %v", err)
	}
}

func TestKebab(t *testing.T) {
	tests := []struct{ in, want string }{
		{"getUsersBookmarks", "get-users-bookmarks"},
		{"Direct Messages", "direct-messages"},
		{"Account Activity", "account-activity"},
		{"streamPostsSample10", "stream-posts-sample10"},
		{"usersIdUnblock", "users-id-unblock"},
		{"getOpenApiSpec", "get-open-api-spec"},
		{"getDMEvents", "get-dm-events"},
		{"tweet.fields", "tweet-fields"},
		{"max_results", "max-results"},
		{"General", "general"},
	}
	for _, tt := range tests {
		if got := Kebab(tt.in); got != tt.want {
			t.Errorf("Kebab(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestAssignFlags(t *testing.T) {
	tests := []struct {
		name   string
		params []Param
		want   []string
	}{
		{"natural", []Param{{Name: "max_results", In: "query"}, {Name: "tweet.fields", In: "query"}}, []string{"max-results", "tweet-fields"}},
		{"reserved", []Param{{Name: "dry_run", In: "query"}, {Name: "json", In: "query"}}, []string{"query-dry-run", "query-json"}},
		{"duplicate natural", []Param{{Name: "user_id", In: "path"}, {Name: "user.id", In: "query"}}, []string{"path-user-id", "query-user-id"}},
		{"prefixed taken", []Param{{Name: "query_dry_run", In: "query"}, {Name: "dry_run", In: "query"}}, []string{"query-dry-run", "query-dry-run-2"}},
		{"same in and name", []Param{{Name: "a_b", In: "query"}, {Name: "a.b", In: "query"}}, []string{"query-a-b", "query-a-b-2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ps := append([]Param(nil), tt.params...)
			assignFlags(ps)
			var got []string
			for _, p := range ps {
				got = append(got, p.Flag)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("flags = %v, want %v", got, tt.want)
			}
		})
	}
}

// Against the real spec: flags are unique per operation and never equal a
// reserved flag; the one known collision is resolved as documented.
func TestFlagCollisionsInSpec(t *testing.T) {
	r := embedded(t)
	reserved := map[string]bool{}
	for _, f := range ReservedFlags {
		reserved[f] = true
	}
	var renamed []string
	for _, op := range r.Operations() {
		seen := map[string]bool{}
		for _, p := range op.Params {
			if p.Flag == "" || reserved[p.Flag] || seen[p.Flag] {
				t.Errorf("%s: bad flag %q for %s", op.ID, p.Flag, p.Name)
			}
			seen[p.Flag] = true
			if p.Flag != FlagName(p.Name) {
				renamed = append(renamed, op.ID+":"+p.Name+"->"+p.Flag)
			}
		}
	}
	want := []string{"updateRules:dry_run->query-dry-run"}
	if !reflect.DeepEqual(renamed, want) {
		t.Errorf("renamed flags = %v, want %v (update the report if the spec changed)", renamed, want)
	}
}

func TestFind(t *testing.T) {
	r := embedded(t)
	tests := []struct {
		method, path, want string
	}{
		{"GET", "/2/users/me", "getUsersMe"},
		{"GET", "/2/users/123", "getUsersById"},
		{"get", "/2/users/123/", "getUsersById"},
		{"GET", "/2/tweets/search/recent", "searchPostsRecent"},
		{"GET", "/2/tweets/search/recent?query=x", "searchPostsRecent"},
		{"GET", "/2/tweets/123", "getPostsById"},
		{"GET", "https://api.x.com/2/tweets/123", "getPostsById"},
		{"POST", "/2/tweets", "createPosts"},
		{"DELETE", "/2/tweets/123", "deletePosts"},
		{"DELETE", "/2/users/1/following/2", "unfollowUser"},
		{"GET", "/2/users/by/username/jack", "getUsersByUsername"},
		{"GET", "/2/tweets/search/stream", "streamPosts"},
		{"GET", "/2/tweets/search/stream/rules", "getRules"},
		{"POST", "/2/tweets/search/stream/rules", "updateRules"},
		{"GET", "/2/users/by/username/jack", "getUsersByUsername"},
		{"GET", "/2/users/by", "getUsersByUsernames"},
		{"GET", "/2/users/search", "searchUsers"},
		{"GET", "/2/nope", ""},
		{"PATCH", "/2/tweets", ""},
	}
	for _, tt := range tests {
		got := ""
		if op := r.Find(tt.method, tt.path); op != nil {
			got = op.ID
		}
		if got != tt.want {
			t.Errorf("Find(%s %s) = %q, want %q", tt.method, tt.path, got, tt.want)
		}
	}
}

// Every concrete path built from a template must find its own operation,
// unless a literal path shadows it (then the literal operation wins).
func TestFindRoundTrip(t *testing.T) {
	r := embedded(t)
	for _, op := range r.Operations() {
		path := regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(op.Path, "12345")
		got := r.Find(op.Method, path)
		if got == nil {
			t.Errorf("%s: Find(%s %s) = nil", op.ID, op.Method, path)
			continue
		}
		if got.ID != op.ID && got.Path == op.Path {
			t.Errorf("%s: Find returned %s for the same template", op.ID, got.ID)
		}
	}
}

func TestGet(t *testing.T) {
	r := embedded(t)
	for _, name := range []string{"getUsersMe", "getusersme", "get-users-me", "GetUsersMe"} {
		op, err := r.Get(name)
		if err != nil || op.ID != "getUsersMe" {
			t.Errorf("Get(%q) = %v, %v", name, op, err)
		}
	}
	_, err := r.Get("getUserMe")
	e, ok := xerr.As(err)
	if !ok || e.Kind != xerr.KindUsage {
		t.Fatalf("unknown op error = %v", err)
	}
	m, _ := e.Details["did_you_mean"].([]string)
	if len(m) == 0 || m[0] != "getUsersMe" {
		t.Errorf("did_you_mean = %v", m)
	}
}

func TestOperationDetails(t *testing.T) {
	r := embedded(t)
	get := func(id string) *Operation {
		op, err := r.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		return op
	}
	if op := get("getOpenApiSpec"); !reflect.DeepEqual(op.Schemes, []xapi.Scheme{xapi.None}) {
		t.Errorf("getOpenApiSpec schemes = %v", op.Schemes)
	}
	op := get("getUsersMe")
	if !reflect.DeepEqual(op.Schemes, []xapi.Scheme{xapi.OAuth1, xapi.OAuth2}) {
		t.Errorf("getUsersMe schemes = %v", op.Schemes)
	}
	if !reflect.DeepEqual(op.Scopes, []string{"tweet.read", "users.read"}) {
		t.Errorf("getUsersMe scopes = %v", op.Scopes)
	}
	if op := get("searchUsers"); op.PageParam != "next_token" {
		t.Errorf("searchUsers page param = %q", op.PageParam)
	}
	for _, id := range []string{"getChatGroupInvite", "downloadComplianceJobResults", "uploadComplianceJobSubmission", "listScheduledCalls"} {
		if get(id).PageParam != "" {
			t.Errorf("%s should not paginate", id)
		}
	}
	for _, id := range []string{"getRules", "updateRules", "getRuleCounts", "getSourceStreamKey"} {
		if get(id).Streaming {
			t.Errorf("%s is not a stream", id)
		}
	}
	if op := get("searchPostsRecent"); op.PageParam != "pagination_token" || op.Group != "posts" {
		t.Errorf("searchPostsRecent page=%q group=%q", op.PageParam, op.Group)
	}
	if op := get("getUsersBookmarks"); op.Param("id").SchemaRef != "UserId" || !op.Param("id").Required {
		t.Errorf("getUsersBookmarks id = %+v", op.Param("id"))
	}
	if op := get("appendMediaUpload"); !op.HasContentType("multipart/form-data") || op.Body.ContentTypes[0] != "application/json" {
		t.Errorf("appendMediaUpload body = %+v", op.Body)
	}
	if op := get("uploadComplianceJobSubmission"); op.HasContentType("application/json") {
		t.Errorf("uploadComplianceJobSubmission body = %+v", op.Body)
	}
	if op := get("getDirectMessagesEvents"); op.Group != "direct-messages" {
		t.Errorf("group = %q", op.Group)
	}
	mr := get("getUsersBookmarks").Param("max_results")
	if mr == nil || mr.Type != "integer" || mr.Minimum == nil || *mr.Minimum != 1 || *mr.Maximum != 100 {
		t.Errorf("max_results = %+v", mr)
	}
	var binary, streaming, paged []string
	for _, op := range r.Operations() {
		if op.Binary {
			binary = append(binary, op.ID)
		}
		if op.Streaming {
			streaming = append(streaming, op.ID)
		}
		if op.PageParam != "" {
			paged = append(paged, op.ID)
		}
	}
	if len(binary) != 3 || len(streaming) != 15 || len(paged) != 52 {
		t.Errorf("binary=%d streaming=%d paged=%d", len(binary), len(streaming), len(paged))
	}
	auth, tok, scopes := r.Security()
	if !strings.HasPrefix(auth, "https://") || !strings.HasPrefix(tok, "https://") || len(scopes) < 20 {
		t.Errorf("Security() = %q %q %d scopes", auth, tok, len(scopes))
	}
}

func TestSchema(t *testing.T) {
	r := embedded(t)
	s, err := r.Schema("#/components/schemas/CreatePostsRequest", 3)
	if err != nil {
		t.Fatal(err)
	}
	m := s.(map[string]any)
	if _, ok := m["properties"].(map[string]any)["text"]; !ok {
		t.Errorf("CreatePostsRequest has no text property: %v", m)
	}
	shallow, _ := r.Schema("CreatePostsRequest", 0)
	deep, _ := r.Schema("CreatePostsRequest", 5)
	sj, _ := json.Marshal(shallow)
	dj, _ := json.Marshal(deep)
	if !strings.Contains(string(sj), `"$ref"`) || len(dj) <= len(sj) {
		t.Errorf("depth 0 should leave nested refs unexpanded (%d vs %d bytes)", len(sj), len(dj))
	}
	if _, err := r.Schema("NoSuchSchema", 1); err == nil {
		t.Error("unknown schema should fail")
	}
}

func TestSchemaCycle(t *testing.T) {
	raw := `{"info":{"version":"t"},"paths":{"/x":{"get":{"operationId":"x","tags":["T"],"responses":{}}}},
	"components":{"schemas":{"A":{"type":"object","properties":{"b":{"$ref":"#/components/schemas/B"}}},
	"B":{"type":"object","properties":{"a":{"$ref":"#/components/schemas/A"}}}}}}`
	r, err := Parse([]byte(raw), "test")
	if err != nil {
		t.Fatal(err)
	}
	s, err := r.Schema("A", 10)
	if err != nil {
		t.Fatal(err)
	}
	b := s.(map[string]any)["properties"].(map[string]any)["b"].(map[string]any)
	a := b["properties"].(map[string]any)["a"].(map[string]any)
	if a["$ref"] != "A" {
		t.Errorf("cycle not cut: %v", a)
	}
}

func TestParseErrors(t *testing.T) {
	for _, raw := range []string{`not json`, `{"paths":{}}`, `{"paths":{"/x":{"get":{"tags":["a"]}}}}`} {
		if _, err := Parse([]byte(raw), "t"); err == nil {
			t.Errorf("Parse(%q) succeeded", raw)
		}
	}
}

func TestLoadSourceOrder(t *testing.T) {
	small := `{"info":{"version":"9.9"},"paths":{"/2/a":{"get":{"operationId":"getA","tags":["Alpha Beta"],"responses":{}}}}}`
	dir := t.TempDir()
	jsonPath := filepath.Join(dir, "s.json")
	if err := os.WriteFile(jsonPath, []byte(small), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("XCLI_HOME", home)

	t.Setenv("XCLI_SPEC", "")
	r, err := loadActive()
	if err != nil || r.Source() != "embedded" {
		t.Fatalf("no overrides: %v %v", r, err)
	}

	gz, _ := Compress([]byte(strings.Replace(small, "9.9", "8.8", 1)))
	if err := os.MkdirAll(filepath.Dir(UserSpecPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(UserSpecPath(), gz, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err = loadActive()
	if err != nil || r.Version() != "8.8" {
		t.Fatalf("home spec: %v %v", r, err)
	}
	if r.Groups()[0] != "alpha-beta" {
		t.Errorf("groups = %v", r.Groups())
	}

	t.Setenv("XCLI_SPEC", jsonPath)
	r, err = loadActive()
	if err != nil || r.Version() != "9.9" {
		t.Fatalf("XCLI_SPEC: %v %v", r, err)
	}

	t.Setenv("XCLI_SPEC", filepath.Join(dir, "missing.json"))
	if _, err := loadActive(); xerr.ExitCode(err) != 2 {
		t.Errorf("missing XCLI_SPEC: %v", err)
	}
}

func BenchmarkEmbeddedParse(b *testing.B) {
	for i := 0; i < b.N; i++ {
		data, _ := Decompress(EmbeddedBytes())
		if _, err := Parse(data, "bench"); err != nil {
			b.Fatal(err)
		}
	}
}
