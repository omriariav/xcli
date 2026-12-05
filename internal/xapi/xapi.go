// Package xapi holds the request/response types shared by the HTTP client
// and the commands that use it.
package xapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
)

// Scheme is an authentication scheme.
type Scheme string

const (
	OAuth1 Scheme = "oauth1" // spec: UserToken
	OAuth2 Scheme = "oauth2" // spec: OAuth2UserToken
	Bearer Scheme = "bearer" // spec: BearerToken
	None   Scheme = "none"
	Auto   Scheme = "auto" // also the meaning of ""
)

// AllSchemes lists the credential-bearing schemes in selection order.
var AllSchemes = []Scheme{OAuth1, OAuth2, Bearer}

// Part is one multipart/form-data part. An empty Filename makes it a plain
// form field.
type Part struct {
	Name, Filename, ContentType string
	Data                        []byte
}

// Request describes one API call.
type Request struct {
	Method          string
	Path            string     // "/2/users/me"; absolute URLs only for X hosts
	Query           url.Values // array params already comma-joined by the caller
	JSONBody        any        // non-nil -> application/json
	Form            url.Values // x-www-form-urlencoded
	Multipart       []Part
	RawBody         []byte
	ContentType     string // for RawBody
	Headers         map[string]string
	Schemes         []Scheme // schemes the operation accepts; nil = all
	Scopes          []string // OAuth2 scopes the operation needs
	Auth            Scheme   // "" / Auto, or a forced scheme
	WaitOnRateLimit bool
	// Operation is the spec operationId, when known. Optional: it only
	// sharpens auth error fixes (`xcli auth login --for <operation>`).
	Operation string
	Sink      io.Writer // non-nil: stream the body here; Response.Body stays empty
}

// RateLimit carries the x-rate-limit-* response headers.
type RateLimit struct {
	Limit, Remaining int
	Reset            int64
}

// Response is a completed API call.
type Response struct {
	Status    int
	Header    http.Header
	Body      []byte
	Scheme    Scheme
	RateLimit *RateLimit
}

// JSON decodes the body into v.
func (r *Response) JSON(v any) error {
	return json.Unmarshal(r.Body, v)
}

// Requester is implemented by the HTTP client and by test fakes.
type Requester interface {
	Do(ctx context.Context, req *Request) (*Response, error)
	Stream(ctx context.Context, req *Request, onLine func(line []byte) error) error
	ResolveScheme(schemes []Scheme, scopes []string, auth Scheme) (Scheme, error)
	Available() map[Scheme]bool // no network
}

// OperationResolver is implemented by requesters that can name the
// operation in their auth-selection errors (client.Client does).
type OperationResolver interface {
	ResolveSchemeFor(operation string, schemes []Scheme, scopes []string, auth Scheme) (Scheme, error)
}

// ErrStopStream is returned by an onLine callback to end Stream with nil.
var ErrStopStream = errors.New("stop stream")
