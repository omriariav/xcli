package auth

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

func fixedSigner(c OAuth1Credentials, nonce string, ts int64) *OAuth1Signer {
	return &OAuth1Signer{
		Creds: c,
		Nonce: func() string { return nonce },
		Now:   func() time.Time { return time.Unix(ts, 0) },
	}
}

func headerParams(t *testing.T, h string) map[string]string {
	t.Helper()
	if !strings.HasPrefix(h, "OAuth ") {
		t.Fatalf("header %q lacks OAuth prefix", h)
	}
	out := map[string]string{}
	for _, part := range strings.Split(strings.TrimPrefix(h, "OAuth "), ", ") {
		k, v, ok := strings.Cut(part, "=")
		if !ok || len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
			t.Fatalf("malformed header part %q", part)
		}
		dv, err := url.PathUnescape(v[1 : len(v)-1])
		if err != nil {
			t.Fatal(err)
		}
		out[k] = dv
	}
	return out
}

// Twitter docs, "Creating a signature".
func TestOAuth1TwitterDocsVector(t *testing.T) {
	s := fixedSigner(OAuth1Credentials{
		ConsumerKey:    "xvz1evFS4wEEPTGEFPHBog",
		ConsumerSecret: "kAcSOqF21Fu85e7zjz7ZN2U4ZRhfV3WpwPAoE3Z7kBw",
		Token:          "370773112-GmHxMAgYyLbNEtIKZeRNFsMKPR9EyMZeS9weJAEb",
		TokenSecret:    "LswwdoUaIvS8ltyTt5jkRh4J50vUPVVHtR2YPi5kE",
	}, "kYjzVBB8Y0ZFabxSWbWovY3uYSQ2pTgmZeNu2VS4cg", 1318622958)
	form := url.Values{"status": {"Hello Ladies + Gentlemen, a signed OAuth request!"}}
	h, err := s.Authorization("POST", "https://api.twitter.com/1.1/statuses/update.json?include_entities=true", form)
	if err != nil {
		t.Fatal(err)
	}
	p := headerParams(t, h)
	if got, want := p["oauth_signature"], "hCtSmYh+iHYCEqBWrE7C7hYmtUk="; got != want {
		t.Fatalf("signature = %q, want %q", got, want)
	}
	// Header serialisation as in the docs: sorted, encoded, quoted.
	want := `OAuth oauth_consumer_key="xvz1evFS4wEEPTGEFPHBog", oauth_nonce="kYjzVBB8Y0ZFabxSWbWovY3uYSQ2pTgmZeNu2VS4cg", oauth_signature="hCtSmYh%2BiHYCEqBWrE7C7hYmtUk%3D", oauth_signature_method="HMAC-SHA1", oauth_timestamp="1318622958", oauth_token="370773112-GmHxMAgYyLbNEtIKZeRNFsMKPR9EyMZeS9weJAEb", oauth_version="1.0"`
	if h != want {
		t.Fatalf("header\n got %s\nwant %s", h, want)
	}

	// The base string from the same document.
	u, _ := url.Parse("https://api.twitter.com/1.1/statuses/update.json")
	base := SignatureBaseString("post", u, []Param{
		{"status", "Hello Ladies + Gentlemen, a signed OAuth request!"},
		{"include_entities", "true"},
		{"oauth_consumer_key", "xvz1evFS4wEEPTGEFPHBog"},
		{"oauth_nonce", "kYjzVBB8Y0ZFabxSWbWovY3uYSQ2pTgmZeNu2VS4cg"},
		{"oauth_signature_method", "HMAC-SHA1"},
		{"oauth_timestamp", "1318622958"},
		{"oauth_token", "370773112-GmHxMAgYyLbNEtIKZeRNFsMKPR9EyMZeS9weJAEb"},
		{"oauth_version", "1.0"},
	})
	wantBase := "POST&https%3A%2F%2Fapi.twitter.com%2F1.1%2Fstatuses%2Fupdate.json&include_entities%3Dtrue%26oauth_consumer_key%3Dxvz1evFS4wEEPTGEFPHBog%26oauth_nonce%3DkYjzVBB8Y0ZFabxSWbWovY3uYSQ2pTgmZeNu2VS4cg%26oauth_signature_method%3DHMAC-SHA1%26oauth_timestamp%3D1318622958%26oauth_token%3D370773112-GmHxMAgYyLbNEtIKZeRNFsMKPR9EyMZeS9weJAEb%26oauth_version%3D1.0%26status%3DHello%2520Ladies%2520%252B%2520Gentlemen%252C%2520a%2520signed%2520OAuth%2520request%2521"
	if base != wantBase {
		t.Fatalf("base\n got %s\nwant %s", base, wantBase)
	}
}

// RFC 5849 §3.4.1.1 worked example: the base string (the RFC does not
// publish the client secrets for this request, so only the base string is
// checkable).
func TestOAuth1RFC5849BaseString(t *testing.T) {
	u, _ := url.Parse("http://EXAMPLE.COM:80/request?b5=%3D%253D&a3=a&c%40=&a2=r%20b")
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		t.Fatal(err)
	}
	form, _ := url.ParseQuery("c2&a3=2+q")
	params := collectParams(q, form, map[string]string{
		"oauth_consumer_key":     "9djdj82h48djs9d2",
		"oauth_token":            "kkk9d7dh3k39sjv7",
		"oauth_signature_method": "HMAC-SHA1",
		"oauth_timestamp":        "137131201",
		"oauth_nonce":            "7d8f3e4a",
	})
	params = append(params, Param{"realm", "Example"}, Param{"oauth_signature", "ignored"})
	got := SignatureBaseString("POST", u, params)
	want := "POST&http%3A%2F%2Fexample.com%2Frequest&a2%3Dr%2520b%26a3%3D2%2520q%26a3%3Da%26b5%3D%253D%25253D%26c%2540%3D%26c2%3D%26oauth_consumer_key%3D9djdj82h48djs9d2%26oauth_nonce%3D7d8f3e4a%26oauth_signature_method%3DHMAC-SHA1%26oauth_timestamp%3D137131201%26oauth_token%3Dkkk9d7dh3k39sjv7"
	if got != want {
		t.Fatalf("base\n got %s\nwant %s", got, want)
	}
}

// OAuth Core 1.0 Appendix A (photos.example.net), a full signature.
func TestOAuth1CoreAppendixA(t *testing.T) {
	s := fixedSigner(OAuth1Credentials{"dpf43f3p2l4k3l03", "kd94hf93k423kf44", "nnch734d00sl2jdk", "pfkkdhi9sl3r4s00"}, "kllo9940pd9333jh", 1191242096)
	h, err := s.Authorization("GET", "http://photos.example.net/photos?file=vacation.jpg&size=original", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := headerParams(t, h)["oauth_signature"]; got != "tR3+Ty81lMeYAr/Fid0kMTYa/WM=" {
		t.Fatalf("signature = %q", got)
	}
}

// Edge cases; expected values computed with an independent stdlib-only
// Python implementation (urllib.parse.quote(safe='~') + hmac).
func TestOAuth1EdgeCases(t *testing.T) {
	s := fixedSigner(OAuth1Credentials{"ck", "c s&+~", "tok", "t s/=*!"}, "NONCE", 1700000000)
	query := url.Values{
		"q":     {"a b", "a+b"},
		"tilde": {"~x~"},
		"star":  {"a*b"},
		"bang":  {"hi!"},
		"uni":   {"שלום 🎉"},
		"empty": {""},
		"dup":   {"2"},
	}
	form := url.Values{"dup": {"1"}, "form_only": {"x y"}}
	raw := "https://api.x.com/2/edge?" + EncodeQuery(query)
	h, err := s.Authorization("POST", raw, form)
	if err != nil {
		t.Fatal(err)
	}
	if got := headerParams(t, h)["oauth_signature"]; got != "rc1fo/wJFkkjoX7rbP2kRXDXFtI=" {
		t.Fatalf("signature = %q", got)
	}
	// Same params with '+'-style query encoding on the wire must sign the same.
	h2, _ := s.Authorization("POST", "https://api.x.com/2/edge?"+query.Encode(), form)
	if h2 != h {
		t.Fatalf("query encoding style changed the signature")
	}
	// A JSON body is never part of the signature: nil form == empty form.
	h3, _ := s.Authorization("POST", raw, nil)
	h4, _ := s.Authorization("POST", raw, url.Values{})
	if h3 != h4 || h3 == h {
		t.Fatalf("form handling wrong")
	}
}

func TestPercentEncode(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"abcXYZ019-._~", "abcXYZ019-._~"},
		{" ", "%20"},
		{"+", "%2B"},
		{"*", "%2A"},
		{"!", "%21"},
		{"'()", "%27%28%29"},
		{"=&%", "%3D%26%25"},
		{"/?#[]@", "%2F%3F%23%5B%5D%40"},
		{"é", "%C3%A9"},
		{"🎉", "%F0%9F%8E%89"},
		{"\n", "%0A"},
	}
	for _, c := range cases {
		if got := PercentEncode(c.in); got != c.want {
			t.Errorf("PercentEncode(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestBaseStringURI(t *testing.T) {
	cases := []struct{ in, want string }{
		{"HTTPS://API.X.COM/2/tweets?x=1#f", "https://api.x.com/2/tweets"},
		{"https://api.x.com:443/2/tweets", "https://api.x.com/2/tweets"},
		{"http://example.com:8080/r", "http://example.com:8080/r"},
		{"https://example.com", "https://example.com/"},
		{"http://127.0.0.1:5555/2/x", "http://127.0.0.1:5555/2/x"},
	}
	for _, c := range cases {
		u, _ := url.Parse(c.in)
		if got := BaseStringURI(u); got != c.want {
			t.Errorf("BaseStringURI(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestOAuth1Defaults(t *testing.T) {
	s := NewOAuth1Signer(OAuth1Credentials{"a", "b", "c", "d"})
	h1, err := s.Authorization("GET", "https://api.x.com/2/users/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	h2, _ := s.Authorization("GET", "https://api.x.com/2/users/me", nil)
	p1, p2 := headerParams(t, h1), headerParams(t, h2)
	if p1["oauth_nonce"] == p2["oauth_nonce"] || len(p1["oauth_nonce"]) != 32 {
		t.Fatalf("nonce not random: %q %q", p1["oauth_nonce"], p2["oauth_nonce"])
	}
	for _, k := range []string{"oauth_consumer_key", "oauth_token", "oauth_timestamp", "oauth_signature_method", "oauth_version", "oauth_signature"} {
		if p1[k] == "" {
			t.Errorf("missing %s", k)
		}
	}
	if strings.Contains(h1, "\"b\"") || strings.Contains(h1, "\"d\"") {
		t.Fatalf("secret leaked into header: %s", h1)
	}
}

func TestOAuth1Redaction(t *testing.T) {
	c := OAuth1Credentials{"KEY123", "SECRET123", "TOKEN123", "TSECRET123"}
	s := NewOAuth1Signer(c)
	for _, f := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		for _, v := range []any{c, s, &c} {
			out := fmt.Sprintf(f, v)
			for _, secret := range []string{"KEY123", "SECRET123", "TOKEN123", "TSECRET123"} {
				if strings.Contains(out, secret) {
					t.Errorf("%s of %T leaked %s: %s", f, v, secret, out)
				}
			}
		}
	}
}
