// Package postcache is xcli's local cache of posts, so that a post already
// fetched (by `read`, or listed by `bookmarks`, `timeline` and the other
// list commands) can be read again without a request.
//
// X bills a post once per UTC day (resources are deduplicated within a
// 24-hour UTC day window, https://docs.x.com/x-api/getting-started/pricing),
// so on the day a post was fetched a cache hit saves time, not money. From
// the next UTC day until the copy expires a hit saves the charge. Each
// entry records billed_day, the last UTC day a read of the post was (or
// would have been) charged; a hit on a later day counts one saved read and
// moves billed_day to that day.
//
// Layout, under the cache directory (<home>/cache):
//
//	posts/<post id>.json   one entry per post (0600, written atomically)
//	stats.json             hit, saved-read, miss and write counters (best effort)
//
// An entry is {"v":1,"id","shape","fetched_at","billed_day","source",
// "payload"}; an entry without billed_day reads as the UTC date of
// fetched_at. Shape
// "read" holds a whole getPostsById response (data + includes) as
// returned; shape "list" holds {"data": <post>, "includes": {"users":
// [<author>]}} taken from a list response. A list entry can stand in for a
// read only when it is Complete.
//
// Reads never fail: a missing, corrupt, expired or unreadable entry is a
// miss. Writes never fail a command either: an error is passed to the
// OnError callback (xcli prints it once with --verbose) and dropped.
package postcache

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/omriariav/xcli/internal/xerr"
)

const (
	// Version is the entry format version; an entry with another is a miss.
	Version = 1
	// ShapeRead and ShapeList are the two kinds of entry.
	ShapeRead = "read"
	ShapeList = "list"

	// DefaultTTL is how long an entry is served after it was fetched.
	DefaultTTL = 7 * 24 * time.Hour
	// DefaultMaxEntries bounds the number of entries kept.
	DefaultMaxEntries = 5000

	// EnvSwitch, EnvTTL and EnvMaxEntries are the environment variables
	// that configure the cache.
	EnvSwitch     = "XCLI_CACHE"
	EnvTTL        = "XCLI_CACHE_TTL"
	EnvMaxEntries = "XCLI_CACHE_MAX_ENTRIES"

	// maxIDLen bounds a post id: snowflakes fit in 19 digits.
	maxIDLen = 20
)

// Settings are the cache's configuration.
type Settings struct {
	Enabled    bool
	TTL        time.Duration
	MaxEntries int
}

// SettingsFromEnv reads XCLI_CACHE (off disables the cache; then nothing
// else is read), XCLI_CACHE_TTL (a Go duration such as 72h, or days such
// as 7d) and XCLI_CACHE_MAX_ENTRIES (a positive integer). An invalid value
// is a usage error naming the variable.
func SettingsFromEnv() (Settings, error) {
	s := Settings{Enabled: true, TTL: DefaultTTL, MaxEntries: DefaultMaxEntries}
	if strings.EqualFold(strings.TrimSpace(os.Getenv(EnvSwitch)), "off") {
		s.Enabled = false
		return s, nil
	}
	if v := strings.TrimSpace(os.Getenv(EnvTTL)); v != "" {
		d, err := ParseTTL(v)
		if err != nil {
			return s, xerr.Usagef("%s=%q is not a valid cache lifetime: use a positive Go duration such as 72h, or days such as 7d", EnvTTL, v)
		}
		s.TTL = d
	}
	if v := strings.TrimSpace(os.Getenv(EnvMaxEntries)); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return s, xerr.Usagef("%s=%q is not a valid bound: use a positive whole number of entries such as 5000", EnvMaxEntries, v)
		}
		s.MaxEntries = n
	}
	return s, nil
}

// ParseTTL parses a lifetime: "<n>d" (whole days) or a Go duration. It must
// be positive.
func ParseTTL(v string) (time.Duration, error) {
	var d time.Duration
	if n, ok := strings.CutSuffix(v, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil {
			return 0, err
		}
		if days > 100000 {
			return 0, errors.New("too long")
		}
		d = time.Duration(days) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(v); err != nil {
			return 0, err
		}
	}
	if d <= 0 {
		return 0, errors.New("not positive")
	}
	return d, nil
}

// FormatTTL prints a lifetime the way XCLI_CACHE_TTL takes it: whole days
// as "7d", anything else as a Go duration.
func FormatTTL(d time.Duration) string {
	if d > 0 && d%(24*time.Hour) == 0 {
		return strconv.FormatInt(int64(d/(24*time.Hour)), 10) + "d"
	}
	return d.String()
}

// Cache is the cache in one directory. Its methods are safe for use by one
// process; two processes may race, and the loser's write simply wins or
// loses (entries are replaced atomically, counters are best effort).
type Cache struct {
	dir     string
	set     Settings
	now     func() time.Time
	onError func(error)

	mu      sync.Mutex
	evicted bool // eviction ran in this process
}

// New returns the cache rooted at dir (<home>/cache). now is the clock for
// expiry and recency; onError receives write-side failures (it may be nil).
func New(dir string, s Settings, now func() time.Time, onError func(error)) *Cache {
	if now == nil {
		now = time.Now
	}
	if s.TTL <= 0 {
		s.TTL = DefaultTTL
	}
	if s.MaxEntries < 1 {
		s.MaxEntries = DefaultMaxEntries
	}
	return &Cache{dir: dir, set: s, now: now, onError: onError}
}

// Dir is the cache directory.
func (c *Cache) Dir() string { return c.dir }

// Settings are the settings in effect.
func (c *Cache) Settings() Settings { return c.set }

func (c *Cache) postsDir() string  { return filepath.Join(c.dir, "posts") }
func (c *Cache) statsPath() string { return filepath.Join(c.dir, "stats.json") }

// ValidID reports whether id can name an entry: 1 to 20 ASCII digits. Only
// such ids ever become a path, so no id can point outside the directory.
func ValidID(id string) bool {
	if id == "" || len(id) > maxIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

func (c *Cache) entryPath(id string) (string, bool) {
	if !ValidID(id) {
		return "", false
	}
	return filepath.Join(c.postsDir(), id+".json"), true
}

// entryID returns the id of an entry file name ("<digits>.json").
func entryID(name string) (string, bool) {
	id, ok := strings.CutSuffix(name, ".json")
	if !ok || !ValidID(id) {
		return "", false
	}
	return id, true
}

func (c *Cache) fail(err error) {
	if err != nil && c.onError != nil {
		c.onError(err)
	}
}

// entry is the file format.
type entry struct {
	V         int             `json:"v"`
	ID        string          `json:"id"`
	Shape     string          `json:"shape"`
	FetchedAt string          `json:"fetched_at"`
	BilledDay string          `json:"billed_day,omitempty"` // YYYY-MM-DD, UTC
	Source    string          `json:"source"`
	Payload   json.RawMessage `json:"payload"`
}

// day is the UTC date of t, as billed_day stores it.
func day(t time.Time) string { return t.UTC().Format("2006-01-02") }

// Hit is an entry served from the cache.
type Hit struct {
	ID        string
	Shape     string
	Source    string
	FetchedAt time.Time
	// Payload is the stored payload, decoded with json.Number for numbers
	// (as App.Decode does), ready to render.
	Payload map[string]any
	// BilledDay is the last UTC day (YYYY-MM-DD) a read of the post was
	// or would have been charged.
	BilledDay string

	raw entry // the entry as stored, for the billed_day rewrite
}

// load reads and validates the entry of id. ok is false for a missing,
// unreadable or invalid entry.
func (c *Cache) load(id string) (*Hit, bool) {
	p, ok := c.entryPath(id)
	if !ok {
		return nil, false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	return decodeEntry(id, b)
}

func decodeEntry(id string, b []byte) (*Hit, bool) {
	var e entry
	if json.Unmarshal(b, &e) != nil || e.V != Version || e.ID != id || (e.Shape != ShapeRead && e.Shape != ShapeList) {
		return nil, false
	}
	at, err := time.Parse(time.RFC3339, e.FetchedAt)
	if err != nil {
		return nil, false
	}
	var payload map[string]any
	dec := json.NewDecoder(bytes.NewReader(e.Payload))
	dec.UseNumber()
	if dec.Decode(&payload) != nil || payload == nil {
		return nil, false
	}
	post, _ := payload["data"].(map[string]any)
	if post == nil {
		return nil, false
	}
	if pid, _ := post["id"].(string); pid != id {
		return nil, false
	}
	billed := e.BilledDay
	if _, err := time.Parse("2006-01-02", billed); err != nil {
		billed = day(at) // written before billed_day existed (or unreadable)
	}
	return &Hit{ID: id, Shape: e.Shape, Source: e.Source, FetchedAt: at.UTC(), Payload: payload, BilledDay: billed, raw: e}, true
}

func (c *Cache) fresh(at time.Time) bool { return c.now().Before(at.Add(c.set.TTL)) }

// Lookup returns the entry of id when it can be served in place of a
// `read`: fresh, and either shape read or a Complete list entry. A hit
// marks the entry recently used and counts a read hit; anything else
// counts a read miss.
//
// A hit on a later UTC day than the entry's billed_day avoided a charge
// (X deduplicates a post only within one UTC day): it also counts a saved
// read, and the entry is rewritten with billed_day set to today, nothing
// else changed, so at most one saved read is counted per post per UTC day.
// A failed rewrite is reported to onError; the hit is still served.
func (c *Cache) Lookup(id string) (*Hit, bool) {
	h, ok := c.load(id)
	if ok && c.fresh(h.FetchedAt) && (h.Shape == ShapeRead || Complete(h.Payload)) {
		now := c.now()
		p, _ := c.entryPath(id)
		var saved int64
		if today := day(now); today > h.BilledDay {
			saved = 1
			e := h.raw
			e.BilledDay = today
			data, err := marshal(e)
			if err == nil {
				err = writeAtomic(p, data)
			}
			c.fail(err)
			h.BilledDay = today
		}
		c.fail(os.Chtimes(p, now, now))
		c.bump(Stats{ReadHits: 1, SavedReads: saved})
		return h, true
	}
	c.bump(Stats{ReadMisses: 1})
	return nil, false
}

// Complete reports whether a list-shape payload renders as `read` would:
// the post refers to no other post (reply, quote, repost), has no media,
// and its author is in includes.users. List commands request the same post
// and user fields as `read` but none of its other expansions, so these are
// exactly the cases where a list object lacks nothing `read` shows.
func Complete(payload map[string]any) bool {
	post, _ := payload["data"].(map[string]any)
	if post == nil {
		return false
	}
	for _, k := range []string{"referenced_posts", "referenced_tweets"} {
		if refs, _ := post[k].([]any); len(refs) > 0 {
			return false
		}
	}
	if att, _ := post["attachments"].(map[string]any); att != nil {
		if keys, _ := att["media_keys"].([]any); len(keys) > 0 {
			return false
		}
	}
	return authorOf(post, payload) != nil
}

// authorOf finds the post's author in payload.includes.users.
func authorOf(post, payload map[string]any) map[string]any {
	aid, _ := post["author_id"].(string)
	if aid == "" {
		return nil
	}
	inc, _ := payload["includes"].(map[string]any)
	users, _ := inc["users"].([]any)
	for _, u := range users {
		if m, ok := u.(map[string]any); ok {
			if id, _ := m["id"].(string); id == aid {
				return m
			}
		}
	}
	return nil
}

// PutRead stores a getPostsById response for id as shape read. The
// payload's data must be the post id.
func (c *Cache) PutRead(id string, payload map[string]any) {
	post, _ := payload["data"].(map[string]any)
	if post == nil || !ValidID(id) {
		return
	}
	if pid, _ := post["id"].(string); pid != id {
		return
	}
	if err := c.write(id, ShapeRead, "read", payload); err != nil {
		c.fail(err)
		return
	}
	c.afterWrites(1)
}

// PutList stores every post of a list response (payload.data) as shape
// list, with its author from payload.includes.users, tagged with source
// (the command name). A fresh shape-read entry is richer and is kept. It
// returns how many entries were written.
func (c *Cache) PutList(source string, payload map[string]any) int {
	posts, _ := payload["data"].([]any)
	n := 0
	for _, v := range posts {
		post, ok := v.(map[string]any)
		if !ok {
			continue
		}
		id, _ := post["id"].(string)
		if !ValidID(id) {
			continue
		}
		if _, full := post["text"]; !full {
			continue // an id-only object (bookmark folders) is not a post to keep
		}
		if h, ok := c.load(id); ok && h.Shape == ShapeRead && c.fresh(h.FetchedAt) {
			continue
		}
		p := map[string]any{"data": post}
		if u := authorOf(post, payload); u != nil {
			p["includes"] = map[string]any{"users": []any{u}}
		}
		if err := c.write(id, ShapeList, source, p); err != nil {
			c.fail(err)
			break // the same failure would repeat for every post
		}
		n++
	}
	if n > 0 {
		c.afterWrites(n)
	}
	return n
}

// Remove deletes the entry of id, if any.
func (c *Cache) Remove(id string) {
	p, ok := c.entryPath(id)
	if !ok {
		return
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.fail(err)
	}
}

func (c *Cache) write(id, shape, source string, payload map[string]any) error {
	p, ok := c.entryPath(id)
	if !ok {
		return nil
	}
	raw, err := marshal(payload)
	if err != nil {
		return err
	}
	now := c.now()
	data, err := marshal(entry{V: Version, ID: id, Shape: shape, FetchedAt: now.UTC().Format(time.RFC3339), BilledDay: day(now), Source: source, Payload: raw})
	if err != nil {
		return err
	}
	if err := writeAtomic(p, data); err != nil {
		return err
	}
	// Recency is kept on the clock the cache runs on.
	return os.Chtimes(p, now, now)
}

func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// writeAtomic writes data to path through a temp file and a rename; the
// directory is created 0700 and the file is 0600.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// afterWrites counts n writes and, once per process, trims the cache to
// its bound.
func (c *Cache) afterWrites(n int) {
	c.bump(Stats{Writes: int64(n)})
	c.mu.Lock()
	run := !c.evicted
	c.evicted = true
	c.mu.Unlock()
	if run {
		c.fail(c.evict())
	}
}

// evict removes the least recently used entries (oldest modification
// time, then lowest id) until at most MaxEntries remain.
func (c *Cache) evict() error {
	des, err := os.ReadDir(c.postsDir())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	var names []string
	for _, de := range des {
		if _, ok := entryID(de.Name()); ok && de.Type().IsRegular() {
			names = append(names, de.Name())
		}
	}
	extra := len(names) - c.set.MaxEntries
	if extra <= 0 {
		return nil
	}
	type file struct {
		name string
		mod  time.Time
	}
	files := make([]file, 0, len(names))
	for _, n := range names {
		fi, err := os.Lstat(filepath.Join(c.postsDir(), n))
		if err != nil {
			continue
		}
		files = append(files, file{n, fi.ModTime()})
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].mod.Equal(files[j].mod) {
			return files[i].mod.Before(files[j].mod)
		}
		return lessID(files[i].name, files[j].name)
	})
	extra = len(files) - c.set.MaxEntries
	var first error
	for i := 0; i < extra; i++ {
		if err := os.Remove(filepath.Join(c.postsDir(), files[i].name)); err != nil && !errors.Is(err, fs.ErrNotExist) && first == nil {
			first = err
		}
	}
	return first
}

// lessID orders "<digits>.json" names numerically.
func lessID(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

// Stats are the counters in stats.json.
//
// ReadHits counts every hit; SavedReads only the hits on a later UTC day
// than the post's last charge, the ones that avoided a charge.
type Stats struct {
	ReadHits   int64  `json:"read_hits"`
	SavedReads int64  `json:"saved_reads"`
	ReadMisses int64  `json:"read_misses"`
	Writes     int64  `json:"writes"`
	Since      string `json:"since,omitempty"`
}

// ReadStats returns the counters (zero when there are none).
func (c *Cache) ReadStats() Stats {
	var s Stats
	if b, err := os.ReadFile(c.statsPath()); err == nil {
		if json.Unmarshal(b, &s) != nil {
			s = Stats{}
		}
	}
	return s
}

// bump adds to the counters. Best effort: a failure goes to onError, and
// two processes may lose one another's update.
func (c *Cache) bump(d Stats) {
	s := c.ReadStats()
	if s.Since == "" {
		s.Since = c.now().UTC().Format(time.RFC3339)
	}
	s.ReadHits += d.ReadHits
	s.SavedReads += d.SavedReads
	s.ReadMisses += d.ReadMisses
	s.Writes += d.Writes
	data, err := marshal(s)
	if err == nil {
		err = writeAtomic(c.statsPath(), data)
	}
	c.fail(err)
}

// Summary describes the entries on disk.
type Summary struct {
	Entries    int
	Bytes      int64
	ByShape    map[string]int
	Expired    int
	Unreadable int
	Oldest     time.Time // zero when there are no readable entries
	Newest     time.Time
}

// Summarize reads every entry. It changes nothing.
func (c *Cache) Summarize() (Summary, error) {
	s := Summary{ByShape: map[string]int{}}
	des, err := os.ReadDir(c.postsDir())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return s, nil
		}
		return s, err
	}
	for _, de := range des {
		id, ok := entryID(de.Name())
		if !ok || !de.Type().IsRegular() {
			continue
		}
		s.Entries++
		if fi, err := de.Info(); err == nil {
			s.Bytes += fi.Size()
		}
		h, ok := c.load(id)
		if !ok {
			s.Unreadable++
			continue
		}
		s.ByShape[h.Shape]++
		if !c.fresh(h.FetchedAt) {
			s.Expired++
		}
		if s.Oldest.IsZero() || h.FetchedAt.Before(s.Oldest) {
			s.Oldest = h.FetchedAt
		}
		if h.FetchedAt.After(s.Newest) {
			s.Newest = h.FetchedAt
		}
	}
	return s, nil
}

// Clear removes entries and returns how many. expiredOnly removes only
// expired and unreadable entries and keeps the counters; otherwise every
// entry, any leftover temp file and stats.json go. dryRun counts without
// removing anything.
func (c *Cache) Clear(expiredOnly, dryRun bool) (int, error) {
	des, err := os.ReadDir(c.postsDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	n := 0
	var first error
	for _, de := range des {
		name := de.Name()
		id, isEntry := entryID(name)
		if !isEntry {
			if !expiredOnly && !dryRun && strings.HasPrefix(name, ".tmp-") {
				_ = os.Remove(filepath.Join(c.postsDir(), name))
			}
			continue
		}
		if !de.Type().IsRegular() {
			continue
		}
		if expiredOnly {
			if h, ok := c.load(id); ok && c.fresh(h.FetchedAt) {
				continue
			}
		}
		if dryRun {
			n++
			continue
		}
		if err := os.Remove(filepath.Join(c.postsDir(), name)); err != nil {
			if !errors.Is(err, fs.ErrNotExist) && first == nil {
				first = err
			}
			continue
		}
		n++
	}
	if !expiredOnly && !dryRun {
		if err := os.Remove(c.statsPath()); err != nil && !errors.Is(err, fs.ErrNotExist) && first == nil {
			first = err
		}
	}
	return n, first
}
