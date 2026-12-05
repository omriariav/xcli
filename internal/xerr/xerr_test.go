package xerr

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestExitCodes(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{nil, 0},
		{errors.New("plain"), 1},
		{&Error{}, 1},
		{&Error{Kind: KindError}, 1},
		{Usagef("u"), 2},
		{Confirmationf("c"), 3},
		{Authf("a"), 4},
		{&Error{Kind: KindAPI}, 5},
		{&Error{Kind: KindRateLimit}, 6},
		{Networkf(errors.New("dial"), "n"), 7},
		{fmt.Errorf("wrapped: %w", Authf("a")), 4},
	}
	for _, c := range cases {
		if got := ExitCode(c.err); got != c.want {
			t.Errorf("ExitCode(%v) = %d, want %d", c.err, got, c.want)
		}
	}
}

func TestErrorTextAndUnwrap(t *testing.T) {
	cause := errors.New("connection refused")
	e := Networkf(cause, "GET %s failed", "/2/x")
	if e.Error() != "GET /2/x failed: connection refused" || !errors.Is(e, cause) {
		t.Fatalf("Networkf = %q", e.Error())
	}
	if (&Error{Err: cause}).Error() != "connection refused" || (&Error{Kind: KindAPI}).Error() != "api" {
		t.Fatal("fallback text wrong")
	}
	got, ok := As(fmt.Errorf("x: %w", e))
	if !ok || got != e {
		t.Fatal("As failed")
	}
	if _, ok := As(errors.New("x")); ok {
		t.Fatal("As matched a plain error")
	}
}

func TestMarshalJSON(t *testing.T) {
	e := &Error{Kind: KindRateLimit, Message: "slow down", Status: 429, Title: "Too Many Requests",
		Errors: []json.RawMessage{json.RawMessage(`{"code":88}`)}, Method: "GET", Path: "/2/x", ResetAt: 100, RetryAfter: 5}
	e.With("missing_scopes", []string{"a"}).With("error", "must not override").With("zeta", 1)
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"error":"slow down","kind":"rate_limit","status":429,"title":"Too Many Requests","errors":[{"code":88}],"method":"GET","path":"/2/x","reset_at":100,"retry_after":5,"missing_scopes":["a"],"zeta":1}`
	if string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
	b, _ = json.Marshal(Usagef("bad flag %s", "--x"))
	if string(b) != `{"error":"bad flag --x","kind":"usage"}` {
		t.Fatalf("minimal = %s", b)
	}
}
