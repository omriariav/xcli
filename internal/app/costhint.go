package app

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/omriariav/xcli/internal/twittertext"
	"github.com/omriariav/xcli/internal/xapi"
)

// What a post with a link cost, as measured. These are ONE measurement,
// taken from `xcli balance` differences on the date below (the balance
// moves in whole cents), and documented in README.md, section "Cost". X
// does not publish per-request prices in the API, so never present them as
// a price list: the wording is always "measured".
const (
	linkPostMeasuredUSD  = 0.20         // a post containing a link
	plainPostMeasuredUSD = 0.01         // a plain-text post
	linkPostMeasuredOn   = "2026-12-13" // date of the measurement
)

// CostHint is attached to the preview of a create-post request whose text
// contains a link, so a caller can see the measured difference before it
// sends and decide to drop the link. It is a hint, not a price.
type CostHint struct {
	Reason      string   `json:"reason"`
	Links       []string `json:"links"`
	MeasuredUSD float64  `json:"measured_usd"`
	BaselineUSD float64  `json:"baseline_usd"`
	MeasuredOn  string   `json:"measured_on"`
	Note        string   `json:"note"`
}

const linkCostNote = "A post with a link was measured at about $0.20 against about $0.01 for plain text (one measurement, from balance differences). X does not publish per-request prices in the API; compare `xcli balance` before and after."

// costHint returns the hint for req, or nil. It applies only to the
// create-post request (operation createPosts, or POST /2/tweets for a raw
// `xcli api` request) with a JSON body whose "text" contains at least one
// URL as X detects it (internal/twittertext, bare domains included).
func costHint(op string, req *xapi.Request) *CostHint {
	if req == nil || req.JSONBody == nil || !isCreatePost(op, req) {
		return nil
	}
	links := twittertext.URLs(bodyText(req.JSONBody))
	if len(links) == 0 {
		return nil
	}
	return &CostHint{
		Reason:      "link",
		Links:       links,
		MeasuredUSD: linkPostMeasuredUSD,
		BaselineUSD: plainPostMeasuredUSD,
		MeasuredOn:  linkPostMeasuredOn,
		Note:        linkCostNote,
	}
}

// isCreatePost: the createPosts operation, or POST /2/tweets however the
// path was written (leading slash or not, full URL, trailing slash).
func isCreatePost(op string, req *xapi.Request) bool {
	if op == "createPosts" || req.Operation == "createPosts" {
		return true
	}
	if !strings.EqualFold(req.Method, http.MethodPost) {
		return false
	}
	p := req.Path
	if i := strings.Index(p, "://"); i >= 0 {
		p = p[i+3:]
		if j := strings.IndexByte(p, '/'); j >= 0 {
			p = p[j:]
		} else {
			p = "/"
		}
	}
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	p = "/" + strings.Trim(p, "/")
	return p == "/2/tweets"
}

// bodyText returns the string "text" field of a JSON body ("" when absent
// or not a string). Bodies are usually map[string]any; anything else is
// read through its JSON encoding.
func bodyText(body any) string {
	if m, ok := body.(map[string]any); ok {
		s, _ := m["text"].(string)
		return s
	}
	data, err := json.Marshal(body)
	if err != nil {
		return ""
	}
	var v struct {
		Text any `json:"text"`
	}
	if json.Unmarshal(data, &v) != nil {
		return ""
	}
	s, _ := v.Text.(string)
	return s
}
