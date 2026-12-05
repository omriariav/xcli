package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// OAuth1Credentials are the four OAuth 1.0a user-context values.
type OAuth1Credentials struct {
	ConsumerKey    string
	ConsumerSecret string
	Token          string
	TokenSecret    string
}

// String never prints secret values.
func (c OAuth1Credentials) String() string { return "OAuth1Credentials{***}" }

// GoString never prints secret values.
func (c OAuth1Credentials) GoString() string { return c.String() }

// Format makes every verb (%v, %+v, %#v, %s, %q) redact.
func (c OAuth1Credentials) Format(f fmt.State, verb rune) { _, _ = f.Write([]byte(c.String())) }

// Complete reports whether all four values are present.
func (c OAuth1Credentials) Complete() bool {
	return c.ConsumerKey != "" && c.ConsumerSecret != "" && c.Token != "" && c.TokenSecret != ""
}

// OAuth1Signer produces OAuth 1.0a HMAC-SHA1 Authorization headers
// (RFC 5849). Nonce and Now are injectable for tests.
type OAuth1Signer struct {
	Creds OAuth1Credentials
	Nonce func() string    // default: 32 random hex chars
	Now   func() time.Time // default: time.Now
}

// String never prints secret values.
func (s *OAuth1Signer) String() string { return "OAuth1Signer{***}" }

// Format makes every verb redact.
func (s *OAuth1Signer) Format(f fmt.State, verb rune) { _, _ = f.Write([]byte(s.String())) }

// NewOAuth1Signer returns a signer with random nonces and the wall clock.
func NewOAuth1Signer(c OAuth1Credentials) *OAuth1Signer {
	return &OAuth1Signer{Creds: c}
}

func randomNonce() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand never fails on supported platforms; fall back to time.
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(b)
}

// Authorization returns the value of the Authorization header for a request
// to rawURL. form holds x-www-form-urlencoded body parameters (nil for any
// other body kind: JSON, multipart and raw bodies are never signed).
func (s *OAuth1Signer) Authorization(method, rawURL string, form url.Values) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("oauth1: invalid request URL")
	}
	nonce := randomNonce
	if s.Nonce != nil {
		nonce = s.Nonce
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	oauth := map[string]string{
		"oauth_consumer_key":     s.Creds.ConsumerKey,
		"oauth_nonce":            nonce(),
		"oauth_signature_method": "HMAC-SHA1",
		"oauth_timestamp":        strconv.FormatInt(now().Unix(), 10),
		"oauth_version":          "1.0",
	}
	if s.Creds.Token != "" {
		oauth["oauth_token"] = s.Creds.Token
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", fmt.Errorf("oauth1: invalid query string")
	}
	params := collectParams(query, form, oauth)
	base := SignatureBaseString(method, u, params)
	oauth["oauth_signature"] = HMACSHA1Signature(base, s.Creds.ConsumerSecret, s.Creds.TokenSecret)

	keys := make([]string, 0, len(oauth))
	for k := range oauth {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("OAuth ")
	for i, k := range keys {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(PercentEncode(k))
		b.WriteString(`="`)
		b.WriteString(PercentEncode(oauth[k]))
		b.WriteString(`"`)
	}
	return b.String(), nil
}

// Param is one name/value pair of the signature base string.
type Param struct{ Key, Value string }

func collectParams(query, form url.Values, oauth map[string]string) []Param {
	var out []Param
	for _, vs := range []url.Values{query, form} {
		for k, vals := range vs {
			for _, v := range vals {
				out = append(out, Param{k, v})
			}
		}
	}
	for k, v := range oauth {
		out = append(out, Param{k, v})
	}
	return out
}

// SignatureBaseString builds the RFC 5849 §3.4.1 base string. params are
// decoded name/value pairs (query, form and oauth_* except oauth_signature
// and realm); repeated names are allowed.
func SignatureBaseString(method string, u *url.URL, params []Param) string {
	return strings.ToUpper(method) + "&" + PercentEncode(BaseStringURI(u)) + "&" + PercentEncode(NormalizeParams(params))
}

// BaseStringURI is scheme://host[:port]/path with scheme and host lowercased,
// default ports dropped, and query/fragment removed (RFC 5849 §3.4.1.2).
func BaseStringURI(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") { // IPv6 literal
		host = "[" + host + "]"
	}
	if p := u.Port(); p != "" && !(scheme == "http" && p == "80") && !(scheme == "https" && p == "443") {
		host += ":" + p
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	return scheme + "://" + host + path
}

// NormalizeParams encodes every name and value, sorts by encoded name then
// encoded value, and joins them as name=value pairs with '&'
// (RFC 5849 §3.4.1.3.2).
func NormalizeParams(params []Param) string {
	enc := make([]Param, 0, len(params))
	for _, p := range params {
		if p.Key == "oauth_signature" || p.Key == "realm" {
			continue
		}
		enc = append(enc, Param{PercentEncode(p.Key), PercentEncode(p.Value)})
	}
	sort.Slice(enc, func(i, j int) bool {
		if enc[i].Key != enc[j].Key {
			return enc[i].Key < enc[j].Key
		}
		return enc[i].Value < enc[j].Value
	})
	parts := make([]string, len(enc))
	for i, p := range enc {
		parts[i] = p.Key + "=" + p.Value
	}
	return strings.Join(parts, "&")
}

// HMACSHA1Signature signs base with key enc(consumerSecret)&enc(tokenSecret)
// and returns the base64 digest.
func HMACSHA1Signature(base, consumerSecret, tokenSecret string) string {
	key := PercentEncode(consumerSecret) + "&" + PercentEncode(tokenSecret)
	mac := hmac.New(sha1.New, []byte(key))
	mac.Write([]byte(base))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// PercentEncode is RFC 3986 §2.1 encoding as RFC 5849 §3.6 requires: every
// byte of the UTF-8 form except ALPHA, DIGIT, '-', '.', '_', '~' becomes
// %XX with upper-case hex.
func PercentEncode(s string) string {
	const hexdig = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isUnreserved(c) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexdig[c>>4])
		b.WriteByte(hexdig[c&15])
	}
	return b.String()
}

func isUnreserved(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
		c == '-' || c == '.' || c == '_' || c == '~'
}

// EncodeQuery serialises v with RFC 3986 encoding (space as %20, never '+'),
// sorted by key, so the bytes on the wire decode to exactly the values that
// were signed.
func EncodeQuery(v url.Values) string {
	if len(v) == 0 {
		return ""
	}
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		for _, val := range v[k] {
			if b.Len() > 0 {
				b.WriteByte('&')
			}
			b.WriteString(PercentEncode(k))
			b.WriteByte('=')
			b.WriteString(PercentEncode(val))
		}
	}
	return b.String()
}
