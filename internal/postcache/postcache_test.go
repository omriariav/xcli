package postcache

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// newCache returns a cache in a fresh temp dir with a settable clock and
// the write errors it reported.
func newCache(t *testing.T, s Settings) (*Cache, *clock, *[]error) {
	t.Helper()
	clk := &clock{now: t0}
	var errs []error
	if s.TTL == 0 {
		s.TTL = DefaultTTL
	}
	if s.MaxEntries == 0 {
		s.MaxEntries = DefaultMaxEntries
	}
	s.Enabled = true
	c := New(filepath.Join(t.TempDir(), "cache"), s, clk.Now, func(err error) { errs = append(errs, err) })
	return c, clk, &errs
}

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func readPayload(id string) map[string]any {
	return map[string]any{
		"data":     map[string]any{"id": id, "text": "t " + id, "author_id": "9"},
		"includes": map[string]any{"users": []any{map[string]any{"id": "9", "username": "zed"}}},
	}
}

func listPayload(ids ...string) map[string]any {
	var data []any
	for _, id := range ids {
		data = append(data, map[string]any{"id": id, "text": "t " + id, "author_id": "9"})
	}
	return map[string]any{"data": data, "includes": map[string]any{"users": []any{map[string]any{"id": "9", "username": "zed"}, map[string]any{"id": "8", "username": "other"}}}}
}

func rawEntry(t *testing.T, c *Cache, id string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(c.postsDir(), id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return decode(t, string(b))
}

func TestSettingsFromEnv(t *testing.T) {
	for _, tc := range []struct {
		sw, ttl, max string
		want         Settings
		errVar       string
	}{
		{want: Settings{true, DefaultTTL, DefaultMaxEntries}},
		{sw: "off", ttl: "garbage", max: "garbage", want: Settings{Enabled: false, TTL: DefaultTTL, MaxEntries: DefaultMaxEntries}},
		{sw: "OFF", want: Settings{Enabled: false, TTL: DefaultTTL, MaxEntries: DefaultMaxEntries}},
		{ttl: "72h", want: Settings{true, 72 * time.Hour, DefaultMaxEntries}},
		{ttl: "3d", want: Settings{true, 3 * 24 * time.Hour, DefaultMaxEntries}},
		{ttl: "90m", max: "10", want: Settings{true, 90 * time.Minute, 10}},
		{ttl: "soon", errVar: EnvTTL},
		{ttl: "0", errVar: EnvTTL},
		{ttl: "0d", errVar: EnvTTL},
		{ttl: "-1h", errVar: EnvTTL},
		{ttl: "1.5d", errVar: EnvTTL},
		{ttl: "d", errVar: EnvTTL},
		{max: "0", errVar: EnvMaxEntries},
		{max: "many", errVar: EnvMaxEntries},
	} {
		t.Setenv(EnvSwitch, tc.sw)
		t.Setenv(EnvTTL, tc.ttl)
		t.Setenv(EnvMaxEntries, tc.max)
		s, err := SettingsFromEnv()
		if tc.errVar != "" {
			def := Settings{true, DefaultTTL, DefaultMaxEntries}
			if err == nil || !strings.Contains(err.Error(), tc.errVar) || !strings.Contains(err.Error(), fmt.Sprintf("%q", tc.ttl+tc.max)) {
				t.Errorf("%+v: err = %v, want one naming %s and its value", tc, err, tc.errVar)
			}
			if s != def {
				t.Errorf("%+v: settings %+v, want the defaults", tc, s)
			}
			continue
		}
		if err != nil || s != tc.want {
			t.Errorf("%+v: got %+v %v", tc, s, err)
		}
	}
	// Both invalid: one error naming both; a valid one is still applied.
	t.Setenv(EnvSwitch, "")
	t.Setenv(EnvTTL, "soon")
	t.Setenv(EnvMaxEntries, "many")
	if _, err := SettingsFromEnv(); err == nil || !strings.Contains(err.Error(), EnvTTL) || !strings.Contains(err.Error(), EnvMaxEntries) {
		t.Errorf("both invalid: %v", err)
	}
	t.Setenv(EnvMaxEntries, "10")
	if s, err := SettingsFromEnv(); err == nil || s.MaxEntries != 10 || s.TTL != DefaultTTL {
		t.Errorf("one invalid: %+v %v", s, err)
	}
	if FormatTTL(7*24*time.Hour) != "7d" || FormatTTL(72*time.Hour) != "3d" || FormatTTL(90*time.Minute) != "1h30m0s" {
		t.Error("FormatTTL")
	}
}

func TestPutReadLookupAndEntryFormat(t *testing.T) {
	c, _, errs := newCache(t, Settings{})
	if _, ok := c.Lookup("20"); ok {
		t.Fatal("hit on an empty cache")
	}
	c.PutRead("20", readPayload("20"))
	h, ok := c.Lookup("20")
	if !ok || h.Shape != ShapeRead || h.Source != "read" || !h.FetchedAt.Equal(t0) || h.Payload["data"].(map[string]any)["text"] != "t 20" {
		t.Fatalf("lookup = %+v %v", h, ok)
	}
	e := rawEntry(t, c, "20")
	if e["v"] != float64(1) || e["id"] != "20" || e["shape"] != "read" || e["fetched_at"] != "2026-12-20T10:30:00Z" || e["billed_day"] != "2026-12-20" || e["source"] != "read" {
		t.Errorf("entry = %v", e)
	}
	if p := e["payload"].(map[string]any); p["includes"] == nil || p["data"] == nil {
		t.Errorf("payload = %v", p)
	}
	st := c.ReadStats()
	if st.ReadHits != 1 || st.ReadMisses != 1 || st.Writes != 1 || st.Since != "2026-12-20T10:30:00Z" {
		t.Errorf("stats = %+v", st)
	}
	// A payload for another id is not stored under this one.
	c.PutRead("21", readPayload("22"))
	if _, err := os.Stat(filepath.Join(c.postsDir(), "21.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("mismatched payload stored")
	}
	if len(*errs) != 0 {
		t.Errorf("errors: %v", *errs)
	}
}

func TestComplete(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
		want          bool
	}{
		{"plain", `{"data":{"id":"1","author_id":"9"},"includes":{"users":[{"id":"9"}]}}`, true},
		{"empty refs and no media keys", `{"data":{"id":"1","author_id":"9","referenced_posts":[],"attachments":{"poll_ids":["5"]}},"includes":{"users":[{"id":"9"}]}}`, true},
		{"no author object", `{"data":{"id":"1","author_id":"9"}}`, false},
		{"other author only", `{"data":{"id":"1","author_id":"9"},"includes":{"users":[{"id":"8"}]}}`, false},
		{"reply", `{"data":{"id":"1","author_id":"9","referenced_posts":[{"type":"replied_to","id":"2"}]},"includes":{"users":[{"id":"9"}]}}`, false},
		{"legacy quote", `{"data":{"id":"1","author_id":"9","referenced_tweets":[{"type":"quoted","id":"2"}]},"includes":{"users":[{"id":"9"}]}}`, false},
		{"reply by in_reply_to_user_id only", `{"data":{"id":"1","author_id":"9","in_reply_to_user_id":"8"},"includes":{"users":[{"id":"9"}]}}`, false},
		{"empty in_reply_to_user_id", `{"data":{"id":"1","author_id":"9","in_reply_to_user_id":""},"includes":{"users":[{"id":"9"}]}}`, true},
		{"media", `{"data":{"id":"1","author_id":"9","attachments":{"media_keys":["3_1"]}},"includes":{"users":[{"id":"9"}]}}`, false},
	} {
		if got := Complete(decode(t, tc.payload)); got != tc.want {
			t.Errorf("%s: Complete = %v", tc.name, got)
		}
	}
}

func TestPutListKeepsFreshReadEntry(t *testing.T) {
	c, clk, _ := newCache(t, Settings{TTL: time.Hour})
	c.PutRead("1", readPayload("1"))
	if n := c.PutList("bookmarks", listPayload("1", "2")); n != 1 {
		t.Errorf("written = %d, want 1 (the read entry is kept)", n)
	}
	if e := rawEntry(t, c, "1"); e["shape"] != "read" {
		t.Errorf("fresh read entry replaced: %v", e)
	}
	e := rawEntry(t, c, "2")
	p := e["payload"].(map[string]any)
	users := p["includes"].(map[string]any)["users"].([]any)
	if e["shape"] != "list" || e["source"] != "bookmarks" || len(users) != 1 || users[0].(map[string]any)["id"] != "9" {
		t.Errorf("list entry = %v", e)
	}
	// A list entry replaces a list entry.
	clk.now = t0.Add(time.Minute)
	c.PutList("timeline", listPayload("2"))
	if e := rawEntry(t, c, "2"); e["source"] != "timeline" || e["fetched_at"] != "2026-12-20T10:31:00Z" {
		t.Errorf("list entry not replaced: %v", e)
	}
	// An expired read entry is replaced.
	clk.now = t0.Add(2 * time.Hour)
	if n := c.PutList("search", listPayload("1")); n != 1 {
		t.Errorf("expired read entry kept")
	}
	if e := rawEntry(t, c, "1"); e["shape"] != "list" || e["source"] != "search" {
		t.Errorf("entry = %v", e)
	}
	// Id-only objects (bookmark folders) are not kept.
	if n := c.PutList("bookmarks", decode(t, `{"data":[{"id":"7"}]}`)); n != 0 {
		t.Errorf("id-only object written")
	}
}

func TestExpiry(t *testing.T) {
	c, clk, _ := newCache(t, Settings{TTL: 72 * time.Hour})
	c.PutRead("1", readPayload("1"))
	clk.now = t0.Add(72*time.Hour - time.Second)
	if _, ok := c.Lookup("1"); !ok {
		t.Error("miss before expiry")
	}
	clk.now = t0.Add(72 * time.Hour)
	if _, ok := c.Lookup("1"); ok {
		t.Error("hit at expiry")
	}
	c.PutRead("1", readPayload("1"))
	if h, ok := c.Lookup("1"); !ok || !h.FetchedAt.Equal(clk.now) {
		t.Errorf("expired entry not replaced: %+v", h)
	}
}

func TestCorruptEntriesAreMisses(t *testing.T) {
	c, _, _ := newCache(t, Settings{})
	if err := os.MkdirAll(c.postsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`not json`,
		`{"v":2,"id":"1","shape":"read","fetched_at":"2026-12-20T10:30:00Z","payload":{"data":{"id":"1"}}}`,
		`{"v":1,"id":"2","shape":"read","fetched_at":"2026-12-20T10:30:00Z","payload":{"data":{"id":"2"}}}`,
		`{"v":1,"id":"1","shape":"other","fetched_at":"2026-12-20T10:30:00Z","payload":{"data":{"id":"1"}}}`,
		`{"v":1,"id":"1","shape":"read","fetched_at":"yesterday","payload":{"data":{"id":"1"}}}`,
		`{"v":1,"id":"1","shape":"read","fetched_at":"2026-12-20T10:30:00Z","payload":{"data":{"id":"2"}}}`,
		`{"v":1,"id":"1","shape":"read","fetched_at":"2026-12-20T10:30:00Z","payload":[]}`,
	} {
		p := filepath.Join(c.postsDir(), "1.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := c.Lookup("1"); ok {
			t.Errorf("hit on corrupt entry %s", body)
		}
		if n := c.PutList("timeline", listPayload("1")); n != 1 {
			t.Errorf("corrupt entry %s not replaced by a list write", body)
		}
		if _, ok := c.Lookup("1"); !ok {
			t.Errorf("replaced entry not served (%s)", body)
		}
	}
}

func TestEvictionLeastRecentlyUsed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache")
	clk := &clock{now: t0}
	s := Settings{Enabled: true, TTL: DefaultTTL, MaxEntries: 3}
	process := func() *Cache { return New(dir, s, clk.Now, func(err error) { t.Error(err) }) }

	p1 := process()
	for i, id := range []string{"1", "2", "3"} {
		clk.now = t0.Add(time.Duration(i) * time.Minute)
		p1.PutRead(id, readPayload(id))
	}
	// Using 1 makes 2 the least recently used.
	clk.now = t0.Add(10 * time.Minute)
	if _, ok := process().Lookup("1"); !ok {
		t.Fatal("miss")
	}
	clk.now = t0.Add(11 * time.Minute)
	p2 := process()
	p2.PutRead("4", readPayload("4"))
	if got := ids(t, dir); got != "1,3,4" {
		t.Errorf("after one eviction: %s, want 1,3,4", got)
	}
	// Eviction runs at most once per process: p2 may exceed the bound
	// until the next process writes.
	clk.now = t0.Add(12 * time.Minute)
	p2.PutRead("5", readPayload("5"))
	if got := ids(t, dir); got != "1,3,4,5" {
		t.Errorf("second eviction in one process: %s", got)
	}
	clk.now = t0.Add(13 * time.Minute)
	process().PutList("bookmarks", listPayload("6"))
	if got := ids(t, dir); got != "4,5,6" {
		t.Errorf("next process: %s, want 4,5,6", got)
	}
}

func ids(t *testing.T, dir string) string {
	t.Helper()
	des, err := os.ReadDir(filepath.Join(dir, "posts"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, de := range des {
		if id, ok := entryID(de.Name()); ok {
			out = append(out, id)
		}
	}
	return strings.Join(out, ",")
}

func TestFileModes(t *testing.T) {
	c, _, _ := newCache(t, Settings{})
	c.PutRead("1", readPayload("1"))
	for p, want := range map[string]os.FileMode{
		c.Dir():                               0o700 | os.ModeDir,
		c.postsDir():                          0o700 | os.ModeDir,
		filepath.Join(c.postsDir(), "1.json"): 0o600,
		c.statsPath():                         0o600,
	} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != want {
			t.Errorf("%s: mode %v, want %v", p, fi.Mode(), want)
		}
	}
	des, _ := os.ReadDir(c.postsDir())
	for _, de := range des {
		if strings.HasPrefix(de.Name(), ".tmp-") {
			t.Errorf("temp file left: %s", de.Name())
		}
	}
}

// No id that is not plain digits ever becomes a path, so nothing can be
// written, read or removed outside the cache directory.
func TestIDsCannotEscape(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "home", "cache")
	c := New(dir, Settings{Enabled: true}, func() time.Time { return t0 }, nil)
	victim := filepath.Join(root, "home", "victim.json")
	if err := os.MkdirAll(filepath.Dir(victim), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := []string{"", "../victim", "../../home/victim", "..", ".", "1/2", `1\2`, "/etc/passwd", "1.json", "-1", "1 ", " 1", "%2e%2e", "١٢", "1\x00", strings.Repeat("9", 21), "1e5", "0x1f"}
	for _, id := range bad {
		if ValidID(id) {
			t.Errorf("ValidID(%q)", id)
		}
		if _, ok := c.entryPath(id); ok {
			t.Errorf("entryPath(%q)", id)
		}
		c.PutRead(id, map[string]any{"data": map[string]any{"id": id, "text": "x"}})
		c.PutList("timeline", map[string]any{"data": []any{map[string]any{"id": id, "text": "x", "author_id": "9"}}})
		c.Remove(id)
		if _, ok := c.Lookup(id); ok {
			t.Errorf("Lookup(%q) hit", id)
		}
	}
	if b, err := os.ReadFile(victim); err != nil || string(b) != "keep" {
		t.Errorf("victim changed: %q %v", b, err)
	}
	// Only the stats file (lookups count misses) may exist; no entry.
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if p != victim && p != c.statsPath() {
			t.Errorf("unexpected file %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"1", "20", strings.Repeat("9", 20)} {
		if !ValidID(id) {
			t.Errorf("ValidID(%q) = false", id)
		}
	}
}

func TestWriteFailureIsReportedNotFatal(t *testing.T) {
	c, _, errs := newCache(t, Settings{})
	// A file where the cache directory should be: every write fails.
	if err := os.MkdirAll(filepath.Dir(c.Dir()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.Dir(), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.PutRead("1", readPayload("1"))
	if n := c.PutList("timeline", listPayload("2", "3")); n != 0 {
		t.Errorf("written = %d", n)
	}
	if _, ok := c.Lookup("1"); ok {
		t.Error("hit")
	}
	if len(*errs) == 0 {
		t.Error("no error reported")
	}
}

func TestSummarizeAndClear(t *testing.T) {
	c, clk, _ := newCache(t, Settings{TTL: time.Hour})
	c.PutRead("1", readPayload("1"))
	clk.now = t0.Add(30 * time.Minute)
	c.PutList("bookmarks", listPayload("2", "3"))
	if err := os.WriteFile(filepath.Join(c.postsDir(), "4.json"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	clk.now = t0.Add(time.Hour) // entry 1 has expired
	s, err := c.Summarize()
	if err != nil {
		t.Fatal(err)
	}
	if s.Entries != 4 || s.ByShape[ShapeRead] != 1 || s.ByShape[ShapeList] != 2 || s.Expired != 1 || s.Unreadable != 1 || !s.Oldest.Equal(t0) || !s.Newest.Equal(t0.Add(30*time.Minute)) || s.Bytes == 0 {
		t.Errorf("summary = %+v", s)
	}
	if n, err := c.Clear(true, true); n != 2 || err != nil {
		t.Errorf("dry-run --expired = %d %v", n, err)
	}
	if got := ids(t, c.Dir()); got != "1,2,3,4" {
		t.Errorf("dry run removed entries: %s", got)
	}
	if n, err := c.Clear(true, false); n != 2 || err != nil {
		t.Errorf("--expired = %d %v", n, err)
	}
	if got := ids(t, c.Dir()); got != "2,3" {
		t.Errorf("after --expired: %s", got)
	}
	if _, err := os.Stat(c.statsPath()); err != nil {
		t.Error("--expired removed the counters")
	}
	if n, err := c.Clear(false, false); n != 2 || err != nil {
		t.Errorf("clear = %d %v", n, err)
	}
	if got := ids(t, c.Dir()); got != "" {
		t.Errorf("after clear: %s", got)
	}
	if _, err := os.Stat(c.statsPath()); !errors.Is(err, fs.ErrNotExist) {
		t.Error("clear kept the counters")
	}
	// Clearing a cache that was never written is fine.
	empty, _, _ := newCache(t, Settings{})
	if n, err := empty.Clear(false, false); n != 0 || err != nil {
		t.Errorf("empty clear = %d %v", n, err)
	}
}

func at(day, hour, min int) time.Time { return time.Date(2026, 12, day, hour, min, 0, 0, time.UTC) }

// lookupStats does one Lookup that must hit and returns the counters.
func lookupStats(t *testing.T, c *Cache, id string) Stats {
	t.Helper()
	if _, ok := c.Lookup(id); !ok {
		t.Fatalf("miss on %s", id)
	}
	return c.ReadStats()
}

// A hit saves a read only on a later UTC day than the post's last charge,
// at most once per post per day; crossing midnight UTC counts even when
// only minutes apart.
func TestSavedReadsByUTCDay(t *testing.T) {
	c, clk, errs := newCache(t, Settings{})
	clk.now = at(20, 23, 50)
	c.PutRead("1", readPayload("1"))
	before := rawEntry(t, c, "1")

	clk.now = at(20, 23, 55)
	if s := lookupStats(t, c, "1"); s.ReadHits != 1 || s.SavedReads != 0 {
		t.Errorf("same UTC day: %+v", s)
	}
	clk.now = at(21, 0, 10) // 20 minutes after the fetch, next UTC day
	if s := lookupStats(t, c, "1"); s.ReadHits != 2 || s.SavedReads != 1 {
		t.Errorf("after midnight UTC: %+v", s)
	}
	after := rawEntry(t, c, "1")
	if after["billed_day"] != "2026-12-21" {
		t.Errorf("billed_day = %v", after["billed_day"])
	}
	delete(before, "billed_day")
	delete(after, "billed_day")
	if a, b := mustJSON(t, before), mustJSON(t, after); a != b {
		t.Errorf("rewrite changed more than billed_day:\n%s\n%s", a, b)
	}
	clk.now = at(21, 18, 0)
	if s := lookupStats(t, c, "1"); s.ReadHits != 3 || s.SavedReads != 1 {
		t.Errorf("second hit that day: %+v", s)
	}
	clk.now = at(23, 9, 0)
	h, ok := c.Lookup("1")
	if s := c.ReadStats(); !ok || s.ReadHits != 4 || s.SavedReads != 2 {
		t.Errorf("two days later: %+v", s)
	}
	if !h.FetchedAt.Equal(at(20, 23, 50)) || h.BilledDay != "2026-12-23" {
		t.Errorf("hit = %v %s", h.FetchedAt, h.BilledDay)
	}
	if s := c.ReadStats(); s.Writes != 1 {
		t.Errorf("the billed_day rewrite counted as a write: %+v", s)
	}
	if len(*errs) != 0 {
		t.Errorf("errors: %v", *errs)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// An entry written before billed_day existed is read as billed on the UTC
// date of its fetched_at.
func TestEntryWithoutBilledDay(t *testing.T) {
	c, clk, _ := newCache(t, Settings{})
	if err := os.MkdirAll(c.postsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"v":1,"id":"1","shape":"read","fetched_at":"2026-12-20T22:00:00Z","source":"read","payload":{"data":{"id":"1","text":"t 1","author_id":"9"}}}`
	p := filepath.Join(c.postsDir(), "1.json")
	if err := os.WriteFile(p, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	clk.now = at(20, 23, 0)
	if s := lookupStats(t, c, "1"); s.SavedReads != 0 {
		t.Errorf("same day as fetched_at: %+v", s)
	}
	if b, _ := os.ReadFile(p); string(b) != old {
		t.Errorf("same-day hit rewrote the entry: %s", b)
	}
	clk.now = at(21, 1, 0)
	if s := lookupStats(t, c, "1"); s.SavedReads != 1 {
		t.Errorf("next day: %+v", s)
	}
	e := rawEntry(t, c, "1")
	if e["billed_day"] != "2026-12-21" || e["fetched_at"] != "2026-12-20T22:00:00Z" || e["v"] != 1.0 {
		t.Errorf("entry = %v", e)
	}
}

// The billed_day rewrite keeps least-recently-used order: the entry used
// last survives eviction.
func TestSavedReadRewriteKeepsRecency(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache")
	clk := &clock{now: at(20, 10, 0)}
	s := Settings{Enabled: true, TTL: DefaultTTL, MaxEntries: 2}
	process := func() *Cache { return New(dir, s, clk.Now, func(err error) { t.Error(err) }) }
	process().PutRead("1", readPayload("1"))
	clk.now = at(20, 10, 1)
	process().PutRead("2", readPayload("2"))
	clk.now = at(21, 9, 0)
	if _, ok := process().Lookup("1"); !ok { // a saved read: rewritten and touched
		t.Fatal("miss")
	}
	fi, err := os.Stat(filepath.Join(dir, "posts", "1.json"))
	if err != nil || !fi.ModTime().Equal(at(21, 9, 0)) {
		t.Errorf("mtime = %v %v", fi.ModTime(), err)
	}
	clk.now = at(21, 9, 1)
	process().PutRead("3", readPayload("3"))
	if got := ids(t, dir); got != "1,3" {
		t.Errorf("after eviction: %s, want 1,3", got)
	}
}

// A failed billed_day rewrite still serves the hit and reports the error.
func TestSavedReadRewriteFailureStillHits(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	c, clk, errs := newCache(t, Settings{})
	c.PutRead("1", readPayload("1"))
	if err := os.Chmod(c.postsDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(c.postsDir(), 0o700) })
	clk.now = t0.Add(24 * time.Hour)
	h, ok := c.Lookup("1")
	if !ok || h.Payload["data"] == nil {
		t.Fatal("hit not served after a failed rewrite")
	}
	if len(*errs) == 0 {
		t.Error("rewrite failure not reported")
	}
	if e := rawEntry(t, c, "1"); e["billed_day"] != "2026-12-20" {
		t.Errorf("entry changed: %v", e["billed_day"])
	}
	// The rewrite failed, so no saved read was counted, and the next hit
	// that day (rewrite failing again) does not count one either.
	clk.now = t0.Add(25 * time.Hour)
	if _, ok := c.Lookup("1"); !ok {
		t.Fatal("second hit not served")
	}
	if s := c.ReadStats(); s.ReadHits != 2 || s.SavedReads != 0 {
		t.Errorf("stats after two failed rewrites: %+v", s)
	}
}

// A list response that includes a post with a fresh read entry was charged
// today, so the read entry's billed_day moves to today: a read hit later
// that day saves nothing, one on the next day saves one.
func TestListRebillsFreshReadEntry(t *testing.T) {
	c, clk, errs := newCache(t, Settings{})
	clk.now = at(20, 10, 0)
	c.PutRead("1", readPayload("1"))
	clk.now = at(21, 9, 0)
	if n := c.PutList("bookmarks", listPayload("1")); n != 0 {
		t.Fatalf("read entry replaced (%d written)", n)
	}
	e := rawEntry(t, c, "1")
	if e["billed_day"] != "2026-12-21" || e["shape"] != "read" || e["fetched_at"] != "2026-12-20T10:00:00Z" {
		t.Errorf("entry = %v", e)
	}
	fi, _ := os.Stat(filepath.Join(c.postsDir(), "1.json"))
	if !fi.ModTime().Equal(at(20, 10, 0)) {
		t.Errorf("the rebill changed recency: %v", fi.ModTime())
	}
	clk.now = at(21, 15, 0)
	if s := lookupStats(t, c, "1"); s.SavedReads != 0 || s.Writes != 1 {
		t.Errorf("hit on the list's day: %+v", s)
	}
	clk.now = at(22, 8, 0)
	if s := lookupStats(t, c, "1"); s.SavedReads != 1 {
		t.Errorf("hit the next day: %+v", s)
	}
	// A list on the read entry's own billed day rewrites nothing.
	b1, _ := os.ReadFile(filepath.Join(c.postsDir(), "1.json"))
	c.PutList("timeline", listPayload("1"))
	if b2, _ := os.ReadFile(filepath.Join(c.postsDir(), "1.json")); string(b1) != string(b2) {
		t.Error("same-day list rewrote the entry")
	}
	if len(*errs) != 0 {
		t.Errorf("errors: %v", *errs)
	}
}

// A full clear removes symlinks (not their targets) and stray temp files
// in posts/ and cache/; it never removes or enters a directory, and
// --expired leaves them alone.
func TestClearRemovesSymlinksAndTempFiles(t *testing.T) {
	c, _, _ := newCache(t, Settings{})
	c.PutRead("1", readPayload("1"))
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	posts := c.postsDir()
	for _, l := range []string{"5.json", "link"} {
		if err := os.Symlink(outside, filepath.Join(posts, l)); err != nil {
			t.Skipf("no symlinks here: %v", err)
		}
	}
	if err := os.Symlink(c.Dir(), filepath.Join(posts, "6.json")); err != nil { // a link to a directory
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(posts, ".tmp-123"), filepath.Join(c.Dir(), ".tmp-456")} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keepDir := filepath.Join(posts, ".tmp-dir")
	if err := os.MkdirAll(filepath.Join(keepDir, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keepDir, "inner", "7.json"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if n, err := c.Clear(true, false); err != nil || n != 0 {
		t.Errorf("--expired: %d %v", n, err)
	}
	if _, err := os.Lstat(filepath.Join(posts, "5.json")); err != nil {
		t.Error("--expired removed a symlink")
	}
	if n, err := c.Clear(false, true); err != nil || n != 1 {
		t.Errorf("dry run: %d %v", n, err)
	}
	if _, err := os.Lstat(filepath.Join(posts, ".tmp-123")); err != nil {
		t.Error("dry run removed a temp file")
	}

	if n, err := c.Clear(false, false); err != nil || n != 1 {
		t.Errorf("clear: %d %v", n, err)
	}
	des, _ := os.ReadDir(posts)
	var left []string
	for _, de := range des {
		left = append(left, de.Name())
	}
	if strings.Join(left, ",") != ".tmp-dir" {
		t.Errorf("left in posts/: %v", left)
	}
	if _, err := os.Stat(filepath.Join(keepDir, "inner", "7.json")); err != nil {
		t.Error("clear entered a directory")
	}
	if _, err := os.Stat(filepath.Join(c.Dir(), ".tmp-456")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("temp file in cache/ kept")
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != `{"v":1}` {
		t.Errorf("symlink target changed: %q %v", b, err)
	}
	if _, err := os.Stat(c.Dir()); err != nil {
		t.Error("cache directory removed")
	}
}

// An entry fetched more than 5 minutes ahead of the cache clock would
// never expire: it is a miss and the next write replaces it.
func TestFutureFetchedAtIsAMiss(t *testing.T) {
	for _, tc := range []struct {
		ahead time.Duration
		hit   bool
	}{
		{4 * time.Minute, true},
		{5 * time.Minute, true},
		{6 * time.Minute, false},
		{30 * 24 * time.Hour, false},
	} {
		c, clk, _ := newCache(t, Settings{})
		clk.now = t0.Add(tc.ahead)
		c.PutRead("1", readPayload("1")) // fetched_at = t0 + ahead
		clk.now = t0
		if _, ok := c.Lookup("1"); ok != tc.hit {
			t.Errorf("%v ahead: hit = %v, want %v", tc.ahead, ok, tc.hit)
		}
		if tc.hit {
			continue
		}
		// Not fresh, so a list write replaces it and clear --expired removes it.
		if n := c.PutList("timeline", listPayload("1")); n != 1 {
			t.Errorf("%v ahead: future entry not replaced", tc.ahead)
		}
		if e := rawEntry(t, c, "1"); e["fetched_at"] != "2026-12-20T10:30:00Z" || e["shape"] != "list" {
			t.Errorf("%v ahead: entry = %v", tc.ahead, e)
		}
		clk.now = t0.Add(tc.ahead)
		c.PutRead("2", readPayload("2"))
		clk.now = t0
		if s, _ := c.Summarize(); s.Expired != 1 {
			t.Errorf("%v ahead: summary %+v", tc.ahead, s)
		}
		if n, _ := c.Clear(true, false); n != 1 {
			t.Errorf("%v ahead: clear --expired removed %d", tc.ahead, n)
		}
	}
}
