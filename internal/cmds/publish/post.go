package publish

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

var idRe = regexp.MustCompile(`^[0-9]{1,19}$`)

// replySettings are the spec's values for reply_settings.
var replySettings = []string{"following", "mentionedUsers", "subscribers", "verified"}

// maxMediaIDs is the spec's maxItems for media.media_ids.
const maxMediaIDs = 20

// postOpts are the options shared by every part of a post or thread.
type postOpts struct {
	replyTo       string // first part replies to this post
	quote         string // first part quotes this post
	replySettings string // every part
	community     string // first part
}

// postResult is one published post.
type postResult struct {
	Part     int      `json:"part,omitempty"`
	ID       string   `json:"id"`
	URL      string   `json:"url"`
	Text     string   `json:"text"`
	MediaIDs []string `json:"media_ids,omitempty"`
}

// postCall is the createPosts request for one part. replyTo and mediaIDs
// may be placeholders in a preview.
func postCall(step, text string, o postOpts, first bool, replyTo string, mediaIDs []string) call {
	b := map[string]any{}
	if text != "" {
		b["text"] = text
	}
	if replyTo != "" {
		b["reply"] = map[string]any{"in_reply_to_tweet_id": replyTo}
	}
	if o.replySettings != "" {
		b["reply_settings"] = o.replySettings
	}
	if first {
		if o.quote != "" {
			b["quote_tweet_id"] = o.quote
		}
		if len(mediaIDs) > 0 {
			b["media"] = map[string]any{"media_ids": mediaIDs}
		}
		if o.community != "" {
			b["community_id"] = o.community
		}
	}
	return call{step: step, op: "createPosts", json: b}
}

func (e *env) postCmd() *cobra.Command {
	var (
		fromFile, replyTo, quote, settings, community string
		mediaIDs, media, alts                         []string
		thread, long                                  bool
	)
	c := &cobra.Command{
		Use:   "post [TEXT]",
		Short: "Publish a post (or an auto-split thread) on X",
		Long: `Publish a post on the authenticated account.

The text comes from TEXT or --from-file PATH ("-" reads stdin). Prefer
--from-file for anything with quotes, apostrophes or newlines: the file is
posted byte for byte (a trailing newline is dropped, CRLF becomes LF).

The text is limited to 280 weighted characters, counted as X counts them
(see "xcli count"). Longer text is a usage error unless --thread splits it
into numbered "i/n: " parts (at paragraph breaks first, then lines,
sentences, words) posted as a reply chain, or --long posts it as one long
post (X Premium accounts, up to 25000).

--media PATH uploads a file first (repeat for several; --alt TEXT gives the
alt text of the --media file in the same position) and attaches it;
--media-id ID attaches media uploaded before. With --thread, media, --quote,
--reply-to and --community apply to the first part; --reply-settings to
every part.

Nothing is sent without --yes: the preview of every request (uploads and
each thread part) is printed and the command exits 3. --dry-run prints the
same and exits 0. The preview of a post whose text contains a link has a
"cost_hint" (the links, and the measured cost of a post with a link against
a plain one). Every length, file and flag is checked before the first
request. If a thread fails midway, the error lists the parts already
published (ids and urls) so they can be deleted or continued.

Output: {"id","url","text"}; for --thread an array with "part".`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			text, given, err := e.readText(args, fromFile)
			if err != nil {
				return err
			}
			o, err := parsePostOpts(replyTo, quote, settings, community)
			if err != nil {
				return err
			}
			return e.runPost(cmd.Context(), postInput{
				text: text, given: given, opts: o, mediaIDs: mediaIDs, media: media, alts: alts,
				thread: thread, long: long,
			})
		},
	}
	f := c.Flags()
	f.StringVar(&fromFile, "from-file", "", `read the text from this file ("-" = stdin)`)
	f.StringVar(&replyTo, "reply-to", "", "reply to this post (URL or id)")
	f.StringVar(&quote, "quote", "", "quote this post (URL or id)")
	f.StringSliceVar(&mediaIDs, "media-id", nil, "attach already uploaded media (comma-separated or repeated)")
	f.StringArrayVar(&media, "media", nil, "upload this file and attach it (repeatable)")
	f.StringArrayVar(&alts, "alt", nil, "alt text for the --media file in the same position (repeatable)")
	f.BoolVar(&thread, "thread", false, "split text over 280 into a numbered thread")
	f.BoolVar(&long, "long", false, "allow one post up to 25000 weighted characters (X Premium)")
	f.StringVar(&settings, "reply-settings", "", "who can reply: "+strings.Join(replySettings, ", "))
	f.StringVar(&community, "community", "", "post into this community (id)")
	return c
}

func parsePostOpts(replyTo, quote, settings, community string) (postOpts, error) {
	var o postOpts
	var err error
	if replyTo != "" {
		if o.replyTo, err = app.ParsePostID(replyTo); err != nil {
			return o, xerr.Usagef("--reply-to: %v", err)
		}
	}
	if quote != "" {
		if o.quote, err = app.ParsePostID(quote); err != nil {
			return o, xerr.Usagef("--quote: %v", err)
		}
	}
	if settings != "" {
		ok := false
		for _, s := range replySettings {
			if s == settings {
				ok = true
			}
		}
		if !ok {
			return o, xerr.Usagef("--reply-settings %q: use one of %s", settings, strings.Join(replySettings, ", "))
		}
		o.replySettings = settings
	}
	if community != "" {
		if !idRe.MatchString(community) {
			return o, xerr.Usagef("--community wants a numeric id, got %q", community)
		}
		o.community = community
	}
	return o, nil
}

type postInput struct {
	text     string
	given    bool
	opts     postOpts
	mediaIDs []string
	media    []string
	alts     []string
	thread   bool
	long     bool
}

func (e *env) runPost(ctx context.Context, in postInput) error {
	// 1. Validate everything before building any request.
	if in.thread && in.long {
		return xerr.Usagef("--thread and --long cannot be combined")
	}
	var ids []string
	for _, id := range in.mediaIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if !idRe.MatchString(id) {
			return xerr.Usagef("--media-id wants numeric media ids, got %q", id)
		}
		ids = append(ids, id)
	}
	if len(in.alts) > len(in.media) {
		return xerr.Usagef("%d --alt for %d --media: each --alt describes the --media file in the same position", len(in.alts), len(in.media))
	}
	files := make([]mediaFile, 0, len(in.media))
	for i, p := range in.media {
		alt := ""
		if i < len(in.alts) {
			alt = in.alts[i]
		}
		mf, err := e.inspectMedia(p, "", alt)
		if err != nil {
			return err
		}
		files = append(files, mf)
	}
	if n := len(ids) + len(files); n > maxMediaIDs {
		return xerr.Usagef("%d media attached; a post takes at most %d", n, maxMediaIDs)
	}
	hasMedia := len(ids)+len(files) > 0
	text := in.text
	if strings.TrimSpace(text) == "" {
		if !hasMedia || in.thread {
			return xerr.Usagef("the post text is empty: pass TEXT or --from-file PATH")
		}
		text = ""
	}
	e.warnShellQuoting(text)

	var parts []string
	switch {
	case in.thread:
		c := weigh(text)
		if len(c.Invalid) > 0 {
			return xerr.Usagef("the text contains characters X rejects: %s", strings.Join(invalidList(c.Invalid), ", "))
		}
		if c.Weighted <= maxWeighted {
			return xerr.Usagef("the text fits in one post (%d weighted characters): post it without --thread", c.Weighted)
		}
		var err error
		if parts, err = splitThread(text); err != nil {
			return err
		}
	case in.long:
		if _, err := checkText("the post", text, longLimit); err != nil {
			return err
		}
		parts = []string{text}
	default:
		if w, err := checkText("the post", text, maxWeighted); err != nil {
			if w > maxWeighted {
				return withHint(err, "split it with --thread, write the parts yourself and use xcli thread, or use --long on an X Premium account")
			}
			return err
		}
		parts = []string{text}
	}

	// 2. The full list of requests, with placeholders for ids not known yet.
	var calls []call
	attach := append([]string(nil), ids...)
	for i, f := range files {
		label := fmt.Sprintf("upload %d/%d", i+1, len(files))
		calls = append(calls, e.uploadCalls(f, label, true)...)
		attach = append(attach, mediaPlaceholder(label))
	}
	calls = append(calls, threadCalls(parts, in.opts, attach, in.thread)...)
	if err := e.guard(ctx, "this post", calls); err != nil {
		return err
	}

	// 3. Send: uploads, then the parts.
	attach = append([]string(nil), ids...)
	var uploaded []map[string]any
	for i, f := range files {
		res, err := e.upload(ctx, f, fmt.Sprintf("upload %d/%d", i+1, len(files)), true)
		if err != nil {
			d := map[string]any{"failed_media": f.path, "posted": []postResult{}}
			if len(uploaded) > 0 {
				d["uploaded_media"] = uploaded
			}
			return progressError(err, fmt.Sprintf("uploading %s failed; nothing was posted", f.path), d)
		}
		uploaded = append(uploaded, res.output())
		attach = append(attach, res.MediaID)
	}
	results, err := e.postParts(ctx, parts, in.opts, attach, in.thread)
	if err != nil {
		if len(uploaded) > 0 {
			if xe, ok := xerr.As(err); ok {
				xe.With("uploaded_media", uploaded)
			}
		}
		return err
	}
	if in.thread {
		return e.writeCompact(results)
	}
	return e.writeCompact(results[0])
}

// withHint appends a hint to a usage error's message.
func withHint(err error, hint string) error {
	if xe, ok := xerr.As(err); ok {
		xe.Message += ": " + hint
	}
	return err
}

// threadCalls are the createPosts calls for parts; part i > 1 replies to a
// placeholder for part i-1's id.
func threadCalls(parts []string, o postOpts, mediaIDs []string, numbered bool) []call {
	calls := make([]call, 0, len(parts))
	for i, p := range parts {
		step := "post"
		if numbered || len(parts) > 1 {
			step = fmt.Sprintf("part %d/%d", i+1, len(parts))
		}
		replyTo := o.replyTo
		if i > 0 {
			replyTo = fmt.Sprintf("{id of part %d}", i)
		}
		calls = append(calls, postCall(step, p, o, i == 0, replyTo, mediaIDs))
	}
	return calls
}

// postParts publishes parts as a reply chain. On a failure after the first
// part, the error lists what is already published.
func (e *env) postParts(ctx context.Context, parts []string, o postOpts, mediaIDs []string, numbered bool) ([]postResult, error) {
	results := make([]postResult, 0, len(parts))
	prev := o.replyTo
	for i, p := range parts {
		step := "post"
		if numbered || len(parts) > 1 {
			step = fmt.Sprintf("part %d/%d", i+1, len(parts))
		}
		var media []string
		if i == 0 {
			media = mediaIDs
		}
		payload, err := e.send(ctx, postCall(step, p, o, i == 0, prev, media))
		if err == nil {
			if id := dataField(payload, "id"); id != "" {
				r := postResult{ID: id, URL: postURL(id), Text: p, MediaIDs: media}
				if numbered || len(parts) > 1 {
					r.Part = i + 1
				}
				results = append(results, r)
				prev = id
				continue
			}
			err = missingData("createPosts", payload)
		}
		if len(parts) == 1 {
			return nil, err
		}
		d := map[string]any{
			"posted":         results,
			"failed_at_part": i + 1,
			"total_parts":    len(parts),
			"unposted_parts": parts[i:],
		}
		msg := fmt.Sprintf("thread stopped at part %d of %d; nothing was published", i+1, len(parts))
		if len(results) > 0 {
			last := results[len(results)-1].ID
			msg = fmt.Sprintf("thread stopped at part %d of %d; parts 1-%d are published (continue with xcli thread --reply-to %s, or delete them with xcli delete)", i+1, len(parts), len(results), last)
			d["continue_reply_to"] = last
		}
		return nil, progressError(err, msg, d)
	}
	return results, nil
}

func (e *env) threadCmd() *cobra.Command {
	var fromFile, replyTo string
	c := &cobra.Command{
		Use:   "thread --from-file PATH",
		Short: "Publish pre-split parts as a thread",
		Long: `Publish a thread whose parts are written by the author.

The file holds the parts separated by a line containing only "---"; each
part is posted exactly as written (surrounding blank lines trimmed), with no
numbering added, each replying to the previous one. --reply-to makes the
first part a reply to an existing post. "-" reads stdin.

Every part is checked (at most 280 weighted characters, no characters X
rejects) before anything is sent; all failing parts are reported at once.
Nothing is sent without --yes: the preview of every part is printed and the
command exits 3 (--dry-run prints it and exits 0). If a part fails, the
error lists the parts already published (ids and urls) and the unposted
ones, so the thread can be deleted or continued with --reply-to.

Output: an array of {"part","id","url","text"}.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if fromFile == "" {
				return xerr.Usagef("thread needs --from-file PATH (parts separated by a line containing only ---)")
			}
			text, _, err := e.readText(nil, fromFile)
			if err != nil {
				return err
			}
			o, err := parsePostOpts(replyTo, "", "", "")
			if err != nil {
				return err
			}
			return e.runThread(cmd.Context(), text, o)
		},
	}
	c.Flags().StringVar(&fromFile, "from-file", "", `file with the parts, separated by lines of "---" ("-" = stdin)`)
	c.Flags().StringVar(&replyTo, "reply-to", "", "make the first part a reply to this post (URL or id)")
	return c
}

// splitParts splits a thread file at lines that contain only "---".
func splitParts(text string) []string {
	var parts []string
	var cur []string
	flush := func() {
		parts = append(parts, strings.TrimSpace(strings.Join(cur, "\n")))
		cur = nil
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "---" {
			flush()
			continue
		}
		cur = append(cur, line)
	}
	flush()
	return parts
}

func (e *env) runThread(ctx context.Context, text string, o postOpts) error {
	parts := splitParts(text)
	type bad struct {
		Part           int    `json:"part"`
		WeightedLength int    `json:"weighted_length"`
		Problem        string `json:"problem"`
	}
	var problems []bad
	for i, p := range parts {
		if p == "" {
			problems = append(problems, bad{Part: i + 1, Problem: "empty"})
			continue
		}
		c := weigh(p)
		switch {
		case len(c.Invalid) > 0:
			problems = append(problems, bad{i + 1, c.Weighted, "contains characters X rejects: " + strings.Join(invalidList(c.Invalid), ", ")})
		case c.Weighted > maxWeighted:
			problems = append(problems, bad{i + 1, c.Weighted, fmt.Sprintf("%d weighted characters; the limit is %d", c.Weighted, maxWeighted)})
		}
	}
	if len(problems) > 0 {
		return xerr.Usagef("%d of %d thread parts cannot be posted; nothing was sent", len(problems), len(parts)).
			With("parts", problems)
	}
	for _, p := range parts {
		e.warnShellQuoting(p)
	}
	if err := e.guard(ctx, "this thread", threadCalls(parts, o, nil, true)); err != nil {
		return err
	}
	results, err := e.postParts(ctx, parts, o, nil, true)
	if err != nil {
		return err
	}
	return e.writeCompact(results)
}

func (e *env) countCmd() *cobra.Command {
	var fromFile string
	c := &cobra.Command{
		Use:   "count [TEXT]",
		Short: "Count a post's weighted length as X does (no network)",
		Long: `Print the weighted length of a post, as X counts it, with no network I/O:
{"weighted_length", "limit": 280, "remaining", "valid", "links"}
("links" is the number of URLs found, 0 when there are none), plus
"invalid_characters" when the text contains characters X rejects. A post
with a link was measured to cost more than a plain one (see "Cost" in the
README); "xcli preview post" shows it as "cost_hint".

Rules (twitter-text v3): characters in U+0000-U+10FF (Latin, Hebrew,
Arabic, Cyrillic, ...), U+2000-U+200D, U+2010-U+201F and U+2032-U+2037 weigh
1, everything else (CJK, most symbols) 2; every URL weighs 23, including
bare domains such as example.com; an emoji weighs 2 however many code
points it has (ZWJ sequences, skin tones, flags, keycaps).

The text is counted as given, not NFC-normalised: decomposed accents
(e + combining mark) count one more per mark than on X. The count is meant
never to be lower than X's; the one known exception is a ZWJ emoji
sequence X does not know (non-standard or newer than X's emoji table),
which X counts per component.

Text from TEXT or --from-file PATH ("-" = stdin), read as post reads it.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(_ *cobra.Command, args []string) error {
			text, given, err := e.readText(args, fromFile)
			if err != nil {
				return err
			}
			if !given {
				return xerr.Usagef("count needs TEXT or --from-file PATH")
			}
			c := weigh(text)
			return e.writeCompact(countResult{
				WeightedLength: c.Weighted,
				Limit:          maxWeighted,
				Remaining:      maxWeighted - c.Weighted,
				Valid:          c.Weighted > 0 && c.Weighted <= maxWeighted && len(c.Invalid) == 0,
				Links:          c.Links,
				Invalid:        invalidList(c.Invalid),
			})
		},
	}
	c.Flags().StringVar(&fromFile, "from-file", "", `read the text from this file ("-" = stdin)`)
	return c
}

// countResult is count's output.
type countResult struct {
	WeightedLength int      `json:"weighted_length"`
	Limit          int      `json:"limit"`
	Remaining      int      `json:"remaining"`
	Valid          bool     `json:"valid"`
	Links          int      `json:"links"`
	Invalid        []string `json:"invalid_characters,omitempty"`
}

func (e *env) deleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <post>",
		Short: "Delete one of your posts",
		Long: `Delete a post of the authenticated account (deletePosts).

<post> is an x.com / twitter.com status URL or a numeric id. Sent only with
--yes; without it the preview is printed (exit 3). Output:
{"deleted": true, "id", "url"}.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return xerr.Usagef("usage: xcli delete <post> (got %d arguments)", len(args))
			}
			id, err := app.ParsePostID(args[0])
			if err != nil {
				return err
			}
			payload, err := e.send(cmd.Context(), call{op: "deletePosts", path: map[string]string{"id": id}})
			if err != nil {
				return err
			}
			d, _ := payload["data"].(map[string]any)
			if deleted, _ := d["deleted"].(bool); !deleted {
				xe := &xerr.Error{Kind: xerr.KindAPI, Message: fmt.Sprintf("X did not confirm that post %s was deleted", id)}
				if errs, ok := payload["errors"]; ok {
					xe = xe.With("api_errors", errs)
				}
				return xe
			}
			// The post is gone from X: drop any cached copy (best effort).
			if pc, err := e.a.PostCache(); err == nil && pc != nil {
				pc.Remove(id)
			}
			return e.writeCompact(map[string]any{"deleted": true, "id": id, "url": postURL(id)})
		},
	}
}

// altLimit is the spec's maxLength for alt_text.text.
const altLimit = 1000

func checkAlt(alt string) error {
	if alt == "" {
		return nil
	}
	if strings.TrimSpace(alt) == "" {
		return xerr.Usagef("--alt is blank")
	}
	if !utf8.ValidString(alt) {
		return xerr.Usagef("--alt is not valid UTF-8")
	}
	if n := utf8.RuneCountInString(alt); n > altLimit {
		return xerr.Usagef("--alt is %d characters; the limit is %d", n, altLimit)
	}
	return nil
}
