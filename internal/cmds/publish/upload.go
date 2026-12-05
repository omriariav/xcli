package publish

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

// mediaFile is a validated local file to upload.
type mediaFile struct {
	path      string
	name      string
	size      int64
	mediaType string
	category  string
	alt       string
}

// extTypes maps file extensions to the media_type values the spec accepts.
var extTypes = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif",
	".webp": "image/webp", ".bmp": "image/bmp", ".tif": "image/tiff", ".tiff": "image/tiff",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/quicktime", ".webm": "video/webm",
	".ts": "video/mp2t", ".srt": "text/srt", ".vtt": "text/vtt",
}

// mediaCategories are the spec's media_category values.
var mediaCategories = []string{"tweet_image", "tweet_gif", "tweet_video", "amplify_video", "dm_image", "dm_gif", "dm_video", "subtitles"}

const mib = 1 << 20

// categoryLimit is X's documented size limit per category (0 = none
// checked here).
func categoryLimit(c string) int64 {
	switch c {
	case "tweet_image", "dm_image":
		return 5 * mib
	case "tweet_gif", "dm_gif":
		return 15 * mib
	case "tweet_video", "dm_video", "amplify_video":
		return 512 * mib
	}
	return 0
}

// processed reports whether X processes media of this category after
// finalize (so its status must be polled before it can be posted).
func processed(c string) bool {
	return strings.HasSuffix(c, "_video") || strings.HasSuffix(c, "_gif")
}

func mediaKind(c string) string {
	switch {
	case strings.HasSuffix(c, "_image"):
		return "photo"
	case strings.HasSuffix(c, "_gif"):
		return "animated_gif"
	case strings.HasSuffix(c, "_video"):
		return "video"
	}
	return c
}

// inspectMedia checks a file before anything is sent: it exists, is a
// regular non-empty file of a type X accepts, and fits its category's
// size limit.
func (e *env) inspectMedia(path, category, alt string) (mediaFile, error) {
	if err := checkAlt(alt); err != nil {
		return mediaFile{}, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return mediaFile{}, xerr.Usagef("media file %s: %v", path, err)
	}
	if !st.Mode().IsRegular() {
		return mediaFile{}, xerr.Usagef("media file %s is not a regular file", path)
	}
	if st.Size() == 0 {
		return mediaFile{}, xerr.Usagef("media file %s is empty", path)
	}
	mt := extTypes[strings.ToLower(filepath.Ext(path))]
	if sniffed := sniff(path); sniffed != "" && sniffed != mt {
		if mt != "" {
			e.a.Warn("%s looks like %s, not %s as its extension says; uploading it as %s", path, sniffed, mt, sniffed)
		}
		mt = sniffed
	}
	if mt == "" {
		return mediaFile{}, xerr.Usagef("media file %s: unsupported type; use an image (jpg, png, gif, webp, bmp, tiff), a video (mp4, mov, webm, ts) or subtitles (srt, vtt)", path)
	}
	if category == "" {
		switch {
		case mt == "image/gif":
			category = "tweet_gif"
		case strings.HasPrefix(mt, "video/"):
			category = "tweet_video"
		case strings.HasPrefix(mt, "image/"):
			category = "tweet_image"
		default:
			category = "subtitles"
		}
	} else {
		ok := false
		for _, c := range mediaCategories {
			if c == category {
				ok = true
			}
		}
		if !ok {
			return mediaFile{}, xerr.Usagef("--category %q: use one of %s", category, strings.Join(mediaCategories, ", "))
		}
	}
	if lim := categoryLimit(category); lim > 0 && st.Size() > lim {
		return mediaFile{}, xerr.Usagef("media file %s is %d bytes; %s allows at most %d MiB", path, st.Size(), category, lim/mib)
	}
	return mediaFile{path: path, name: filepath.Base(path), size: st.Size(), mediaType: mt, category: category, alt: alt}, nil
}

// sniff returns the media type of the file's content when Go recognises it
// as one the spec accepts, else "".
func sniff(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, _ := io.ReadFull(f, buf)
	t := http.DetectContentType(buf[:n])
	switch t {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "image/bmp", "video/mp4", "video/webm":
		return t
	}
	return ""
}

func (e *env) segments(size int64) int {
	return int((size + int64(e.segment) - 1) / int64(e.segment))
}

// ---- the requests of one upload ----

func initCall(label string, f mediaFile) call {
	return call{step: label + ": initialize", op: "initializeMediaUpload", json: map[string]any{
		"media_type":     f.mediaType,
		"total_bytes":    f.size,
		"media_category": f.category,
	}}
}

func appendCall(label string, idx, n int, id, name string, data []byte) call {
	return call{
		step: fmt.Sprintf("%s: append segment %d/%d", label, idx+1, n),
		op:   "appendMediaUpload",
		path: map[string]string{"id": id},
		parts: []xapi.Part{
			{Name: "segment_index", Data: []byte(strconv.Itoa(idx))},
			{Name: "media", Filename: name, ContentType: "application/octet-stream", Data: data},
		},
	}
}

func finalizeCall(label, id string) call {
	return call{step: label + ": finalize", op: "finalizeMediaUpload", path: map[string]string{"id": id}}
}

func statusCall(label, id string) call {
	return call{step: label + ": processing status (GET, repeated until processing ends)", op: "getMediaUploadStatus",
		query: url.Values{"command": {"STATUS"}, "media_id": {id}}}
}

func metadataCall(label, id, alt string) call {
	return call{step: label + ": alt text", op: "createMediaMetadata", json: map[string]any{
		"id":       id,
		"metadata": map[string]any{"alt_text": map[string]any{"text": alt}},
	}}
}

// mediaPlaceholder stands for an upload's media id in a preview.
func mediaPlaceholder(label string) string { return "{media_id of " + label + "}" }

// uploadCalls is the preview of one upload: the media id is a placeholder,
// the segments carry no data (only their size is shown).
func (e *env) uploadCalls(f mediaFile, label string, wait bool) []call {
	ph := mediaPlaceholder(label)
	calls := []call{initCall(label, f)}
	n := e.segments(f.size)
	zero := make([]byte, min(int64(e.segment), f.size))
	for i := 0; i < n; i++ {
		sz := min(int64(e.segment), f.size-int64(i)*int64(e.segment))
		calls = append(calls, appendCall(label, i, n, ph, f.name, zero[:sz]))
	}
	calls = append(calls, finalizeCall(label, ph))
	if wait && processed(f.category) {
		calls = append(calls, statusCall(label, ph))
	}
	if f.alt != "" {
		calls = append(calls, metadataCall(label, ph, f.alt))
	}
	return calls
}

// uploadResult is an uploaded media file.
type uploadResult struct {
	MediaID  string
	MediaKey string
	Type     string
	State    string // processing state when not finished ("" or "succeeded" when ready)
}

func (r uploadResult) output() map[string]any {
	m := map[string]any{"media_id": r.MediaID, "media_key": r.MediaKey, "type": r.Type}
	if r.State != "" && r.State != "succeeded" {
		m["processing_state"] = r.State
	}
	return m
}

// upload sends one file: initialize, every segment, finalize, then (with
// wait) polls the processing status, then sets the alt text. Errors after
// initialize carry the media id.
func (e *env) upload(ctx context.Context, f mediaFile, label string, wait bool) (uploadResult, error) {
	p, err := e.send(ctx, initCall(label, f))
	if err != nil {
		return uploadResult{}, progressError(err, label+": initialize failed", nil)
	}
	res := uploadResult{MediaID: dataField(p, "id"), MediaKey: dataField(p, "media_key"), Type: mediaKind(f.category)}
	if res.MediaID == "" {
		return uploadResult{}, missingData("initializeMediaUpload", p)
	}
	failed := func(err error, what string) error {
		return progressError(err, fmt.Sprintf("%s: %s failed (media_id %s)", label, what, res.MediaID), map[string]any{"media_id": res.MediaID})
	}

	fh, err := os.Open(f.path)
	if err != nil {
		return res, failed(err, "reading the file")
	}
	defer fh.Close()
	n := e.segments(f.size)
	for i := 0; i < n; i++ {
		sz := min(int64(e.segment), f.size-int64(i)*int64(e.segment))
		buf := make([]byte, sz)
		if _, err := io.ReadFull(fh, buf); err != nil {
			return res, failed(fmt.Errorf("the file changed while uploading: %w", err), "reading the file")
		}
		if _, err := e.send(ctx, appendCall(label, i, n, res.MediaID, f.name, buf)); err != nil {
			return res, failed(err, fmt.Sprintf("append segment %d/%d", i+1, n))
		}
	}
	if extra, _ := fh.Read(make([]byte, 1)); extra > 0 {
		return res, failed(fmt.Errorf("the file grew while uploading"), "reading the file")
	}

	p, err = e.send(ctx, finalizeCall(label, res.MediaID))
	if err != nil {
		return res, failed(err, "finalize")
	}
	if id := dataField(p, "id"); id != "" {
		res.MediaID = id
	}
	if k := dataField(p, "media_key"); k != "" {
		res.MediaKey = k
	}
	state, after, info := processing(p)
	res.State = state
	if wait {
		for polls := 0; state == "pending" || state == "in_progress"; polls++ {
			if polls >= e.maxPolls {
				return res, (&xerr.Error{Kind: xerr.KindError, Message: fmt.Sprintf(
					"%s: media %s is still %s after %d status checks; check it with: xcli media get-media-upload-status --media-id %s",
					label, res.MediaID, state, polls, res.MediaID)}).With("media_id", res.MediaID)
			}
			if err := e.sleep(ctx, pollDelay(after)); err != nil {
				return res, failed(err, "waiting for processing")
			}
			p, err = e.send(ctx, statusCall(label, res.MediaID))
			if err != nil {
				return res, failed(err, "processing status")
			}
			state, after, info = processing(p)
			if state == "" {
				state = "succeeded" // no processing_info: ready
			}
			res.State = state
		}
	}
	if state == "failed" {
		xe := &xerr.Error{Kind: xerr.KindAPI, Message: fmt.Sprintf("%s: X failed to process media %s", label, res.MediaID)}
		return res, xe.With("media_id", res.MediaID).With("processing_info", info)
	}
	if f.alt != "" {
		if _, err := e.send(ctx, metadataCall(label, res.MediaID, f.alt)); err != nil {
			return res, failed(err, "setting the alt text")
		}
	}
	return res, nil
}

// processing reads data.processing_info: its state, check_after_secs and
// the raw object ("" state when absent).
func processing(p map[string]any) (state string, after int, info map[string]any) {
	d, _ := p["data"].(map[string]any)
	info, _ = d["processing_info"].(map[string]any)
	if info == nil {
		return "", 0, nil
	}
	state, _ = info["state"].(string)
	switch v := info["check_after_secs"].(type) {
	case json.Number:
		n, _ := v.Int64()
		after = int(n)
	case float64:
		after = int(v)
	}
	return state, after, info
}

// pollDelay is check_after_secs bounded to 1..60 seconds.
func pollDelay(after int) time.Duration {
	if after < 1 {
		after = 1
	}
	if after > 60 {
		after = 60
	}
	return time.Duration(after) * time.Second
}

func (e *env) uploadCmd() *cobra.Command {
	var category, alt string
	c := &cobra.Command{
		Use:   "upload <PATH>",
		Short: "Upload an image, GIF or video and print its media id",
		Long: `Upload a media file with the chunked upload: initializeMediaUpload
(media_type from the file, total_bytes, media_category inferred as
tweet_image, tweet_gif or tweet_video unless --category says otherwise),
appendMediaUpload for each 1 MiB segment (multipart), finalizeMediaUpload.

Videos and GIFs are processed by X after finalize. With the global --wait
flag (or with --alt) the command polls getMediaUploadStatus, waiting the
check_after_secs X asks for, until processing succeeds; without it the
output carries "processing_state" and the id is usable once processing
ends. --alt TEXT sets the alt text (createMediaMetadata, at most 1000
characters).

The file's existence, type and size (images 5 MiB, GIFs 15 MiB, videos
512 MiB) are checked before anything is sent. Nothing is sent without
--yes: the preview of every request is printed and the command exits 3
(--dry-run prints it and exits 0).

Output: {"media_id","media_key","type"}; attach it with
xcli post --media-id ID.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return xerr.Usagef("usage: xcli upload <PATH> (got %d arguments)", len(args))
			}
			f, err := e.inspectMedia(args[0], category, alt)
			if err != nil {
				return err
			}
			wait := e.a.Opts.Wait || alt != ""
			if err := e.guard(cmd.Context(), "this upload", e.uploadCalls(f, "upload", wait)); err != nil {
				return err
			}
			res, err := e.upload(cmd.Context(), f, "upload", wait)
			if err != nil {
				return err
			}
			return e.writeCompact(res.output())
		},
	}
	c.Flags().StringVar(&category, "category", "", "media_category: "+strings.Join(mediaCategories, ", "))
	c.Flags().StringVar(&alt, "alt", "", "alt text (at most 1000 characters)")
	return c
}
