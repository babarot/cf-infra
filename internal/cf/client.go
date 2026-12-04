// Package cf is the boundary to the Cloudflare API. It wraps the SDK's
// low-level request methods and works with raw JSON, so that comparison and
// write-back keep every field Cloudflare returns (ADR-005).
//
// It owns paging, the classification of errors, the retry policy of writes
// and request counting. Domain packages build paths and bodies; they never
// see the SDK.
package cf

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cloudflare/cloudflare-go/v7"
	"github.com/cloudflare/cloudflare-go/v7/option"
)

// Options configure a Client.
type Options struct {
	Token string
	// BaseURL and HTTPClient point the client at a fake API in tests.
	BaseURL    string
	HTTPClient *http.Client
	// MaxRetries is the SDK's retry count for reads and idempotent writes.
	// Negative means the SDK default. Tests set 0.
	MaxRetries int
	// RateLimitWait is how long a non-idempotent write waits after a 429
	// before it is sent again, when the response names no Retry-After.
	RateLimitWait time.Duration
}

// Client sends requests to the Cloudflare API.
type Client struct {
	sdk      *cloudflare.Client
	requests atomic.Int64
	wait     time.Duration
}

// New returns a client for opts.
func New(opts Options) *Client {
	c := &Client{wait: opts.RateLimitWait}
	if c.wait == 0 {
		c.wait = 2 * time.Second
	}
	ro := []option.RequestOption{
		option.WithAPIToken(opts.Token),
		option.WithMiddleware(func(r *http.Request, next option.MiddlewareNext) (*http.Response, error) {
			c.requests.Add(1)
			return next(r)
		}),
	}
	if opts.BaseURL != "" {
		ro = append(ro, option.WithBaseURL(opts.BaseURL))
	}
	if opts.HTTPClient != nil {
		ro = append(ro, option.WithHTTPClient(opts.HTTPClient))
	}
	if opts.MaxRetries >= 0 {
		ro = append(ro, option.WithMaxRetries(opts.MaxRetries))
	}
	c.sdk = cloudflare.NewClient(ro...)
	return c
}

// Requests returns how many HTTP requests the client has sent, retries
// included.
func (c *Client) Requests() int64 { return c.requests.Load() }

type envelope struct {
	Success    bool            `json:"success"`
	Errors     []Message       `json:"errors"`
	Result     json.RawMessage `json:"result"`
	ResultInfo *resultInfo     `json:"result_info"`
}

type resultInfo struct {
	Page       int `json:"page"`
	PerPage    int `json:"per_page"`
	Count      int `json:"count"`
	TotalCount int `json:"total_count"`
	TotalPages int `json:"total_pages"`
}

// Message is one entry of a response's errors.
type Message struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Get reads one object and returns its result.
func (c *Client) Get(ctx context.Context, path string) (json.RawMessage, error) {
	var env envelope
	if err := c.sdk.Get(ctx, path, nil, &env); err != nil {
		return nil, wrap(http.MethodGet, path, err)
	}
	if !env.Success {
		return nil, &Error{Method: http.MethodGet, Path: path, Status: http.StatusOK, Errors: env.Errors}
	}
	return env.Result, nil
}

// perPage is the page size of List. 50 is the largest every list endpoint
// cf-infra uses accepts (zones allow no more).
const perPage = 50

// List reads every page of a list endpoint. It reads the next page while a
// page is full and stops at the first page that is not. A page whose
// result_info is missing, or whose count differs from the items it holds,
// gives an *IncompleteError, so that a missing item is never read as absent.
//
// total_count and total_pages are not used: right after a write the API
// reports them from a count that lags by seconds while the items are
// already current (measured on the DNS records list), and stopping at a stale total_pages would drop the last page.
func (c *Client) List(ctx context.Context, path string, query url.Values) ([]json.RawMessage, error) {
	var all []json.RawMessage
	for page := 1; ; page++ {
		q := url.Values{}
		maps.Copy(q, query)
		q.Set("page", strconv.Itoa(page))
		q.Set("per_page", strconv.Itoa(perPage))
		full := path + "?" + q.Encode()
		var env envelope
		if err := c.sdk.Get(ctx, full, nil, &env); err != nil {
			return nil, wrap(http.MethodGet, path, err)
		}
		if !env.Success {
			return nil, &Error{Method: http.MethodGet, Path: path, Status: http.StatusOK, Errors: env.Errors}
		}
		var items []json.RawMessage
		if err := json.Unmarshal(env.Result, &items); err != nil {
			return nil, fmt.Errorf("GET %s: result is not a list: %w", path, err)
		}
		info := env.ResultInfo
		if info == nil {
			return nil, &IncompleteError{Path: path, Reason: "the response has no result_info"}
		}
		if info.PerPage != 0 && info.PerPage != perPage {
			return nil, &IncompleteError{Path: path, Reason: fmt.Sprintf("pages hold %d items, not the %d asked for", info.PerPage, perPage)}
		}
		if info.Count != len(items) {
			return nil, &IncompleteError{Path: path, Reason: fmt.Sprintf("page %d holds %d items, its result_info says %d", page, len(items), info.Count)}
		}
		all = append(all, items...)
		if len(items) < perPage {
			return all, nil
		}
	}
}

// WriteMode says whether a write may be sent again.
type WriteMode int

const (
	// Idempotent writes (PUT and PATCH of a whole value) are retried by the
	// SDK: sending the same body again gives the same result.
	Idempotent WriteMode = iota
	// NonIdempotent writes (creations and DNS batches) are not retried,
	// except after 429, which says the request was not processed. A
	// connection error or a 5xx gives an *Error with OutcomeUnknown.
	NonIdempotent
)

// maxRateLimitRetries bounds how often a non-idempotent write is sent again
// after 429.
const maxRateLimitRetries = 5

// Write sends a write and returns its result.
func (c *Client) Write(ctx context.Context, method, path string, body any, mode WriteMode) (json.RawMessage, error) {
	var opts []option.RequestOption
	if mode == NonIdempotent {
		opts = append(opts, option.WithMaxRetries(0))
	}
	for attempt := 0; ; attempt++ {
		var env envelope
		err := c.sdk.Execute(ctx, method, path, body, &env, opts...)
		if err == nil {
			if !env.Success {
				return nil, &Error{Method: method, Path: path, Status: http.StatusOK, Errors: env.Errors, outcome: OutcomeRejected}
			}
			return env.Result, nil
		}
		e := wrap(method, path, err)
		var apiErr *Error
		if mode == NonIdempotent && errors.As(e, &apiErr) && apiErr.Status == http.StatusTooManyRequests && attempt < maxRateLimitRetries {
			if err := sleep(ctx, apiErr.retryAfter(c.wait)); err != nil {
				return nil, err
			}
			continue
		}
		// A 5xx to a write may have been applied on the server.
		if errors.As(e, &apiErr) && apiErr.Status >= 500 {
			apiErr.outcome = OutcomeUnknown
		}
		return nil, e
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Outcome says what an error tells about a write.
type Outcome int

const (
	// OutcomeRejected: the API answered with an error; nothing was applied.
	OutcomeRejected Outcome = iota
	// OutcomeUnknown: whether the write was applied is not known (no
	// response, or a 5xx).
	OutcomeUnknown
)

// Error is an error response, or a request that got no response.
type Error struct {
	Method string
	Path   string
	// Status is the HTTP status; 0 when no response arrived.
	Status int
	Errors []Message
	// Cause is the transport error when no response arrived.
	Cause   error
	outcome Outcome
	header  http.Header
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return fmt.Sprintf("%s %s: no response: %v", e.Method, e.Path, e.Cause)
	}
	var msgs []string
	for _, m := range e.Errors {
		msgs = append(msgs, fmt.Sprintf("%s (code %d)", m.Message, m.Code))
	}
	if len(msgs) == 0 {
		return fmt.Sprintf("%s %s: HTTP %d", e.Method, e.Path, e.Status)
	}
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.Path, e.Status, strings.Join(msgs, "; "))
}

func (e *Error) Unwrap() error { return e.Cause }

// Outcome reports what the error tells about a write.
func (e *Error) Outcome() Outcome { return e.outcome }

// HasCode reports whether the response carries the Cloudflare error code.
func (e *Error) HasCode(code int) bool {
	for _, m := range e.Errors {
		if m.Code == code {
			return true
		}
	}
	return false
}

func (e *Error) retryAfter(def time.Duration) time.Duration {
	if s := e.header.Get("Retry-After"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 0 {
			return time.Duration(n) * time.Second
		}
	}
	return def
}

// wrap turns an SDK error into an *Error. A context error is returned as
// is, so that an interrupted run is not reported as a failed request.
func wrap(method, path string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if apiErr, ok := errors.AsType[*cloudflare.Error](err); ok {
		e := &Error{Method: method, Path: path, Status: apiErr.StatusCode, outcome: OutcomeRejected}
		var body envelope
		if json.Unmarshal([]byte(apiErr.JSON.RawJSON()), &body) == nil {
			e.Errors = body.Errors
		}
		if apiErr.Response != nil {
			e.header = apiErr.Response.Header
		}
		return e
	}
	return &Error{Method: method, Path: path, Cause: err, outcome: OutcomeUnknown}
}

// IncompleteError says a listing could not be read whole.
type IncompleteError struct {
	Path   string
	Reason string
}

func (e *IncompleteError) Error() string {
	return fmt.Sprintf("GET %s: the listing is incomplete: %s", e.Path, e.Reason)
}
