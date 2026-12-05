// Package cf is the boundary to the Cloudflare API. It sends requests with
// net/http and works with raw JSON, so that comparison and write-back keep
// every field Cloudflare returns (ADR-005, ADR-010).
//
// It owns the base URL and authentication, paging, the retry policy, the
// classification of responses and errors, and request counting. Domain
// packages build paths and bodies; they never see HTTP.
package cf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// DefaultBaseURL is the Cloudflare API. Only Options.BaseURL changes it;
// no environment variable does (ADR-004).
const DefaultBaseURL = "https://api.cloudflare.com/client/v4/"

// userAgent names cf-infra in requests.
const userAgent = "cf-infra"

// Retry policy (ADR-010).
const (
	// defaultMaxRetries is how often a read or an idempotent write is sent
	// again after a response that says it may be.
	defaultMaxRetries = 2
	// maxRateLimitRetries bounds how often a non-idempotent write is sent
	// again after 429.
	maxRateLimitRetries = 5
	// maxRetryAfter is the longest Retry-After cf-infra waits. A longer one
	// fails the request rather than hold the run.
	maxRetryAfter = time.Minute
	// responseHeaderTimeout bounds the wait for a response. A DNS batch of
	// 200 operations answers within seconds.
	responseHeaderTimeout = 2 * time.Minute
	// requestTimeout bounds one attempt, the body included, so that a body
	// that stops arriving does not hold the run.
	requestTimeout = 5 * time.Minute
)

// Options configure a Client.
type Options struct {
	Token string
	// BaseURL and HTTPClient point the client at a fake API in tests.
	BaseURL    string
	HTTPClient *http.Client
	// MaxRetries is the retry count for reads and idempotent writes.
	// Negative means the default. Tests set 0.
	MaxRetries int
	// RetryWait is the first wait between retries, doubled each time up to
	// 8 s, when the response names no Retry-After. Zero means 0.5 s.
	RetryWait time.Duration
}

// Client sends requests to the Cloudflare API.
type Client struct {
	http       *http.Client
	base       *url.URL
	token      string
	maxRetries int
	wait       time.Duration
	requests   atomic.Int64
}

// New returns a client for opts.
func New(opts Options) *Client {
	base := opts.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	u, err := url.Parse(base)
	if err != nil {
		panic(fmt.Sprintf("cf: base URL %q: %v", base, err))
	}
	c := &Client{base: u, token: opts.Token, maxRetries: opts.MaxRetries, wait: opts.RetryWait, http: opts.HTTPClient}
	if c.maxRetries < 0 {
		c.maxRetries = defaultMaxRetries
	}
	if c.wait == 0 {
		c.wait = 500 * time.Millisecond
	}
	if c.http == nil {
		t := &http.Transport{}
		if d, ok := http.DefaultTransport.(*http.Transport); ok {
			t = d.Clone()
		}
		t.ResponseHeaderTimeout = responseHeaderTimeout
		c.http = &http.Client{Transport: t, Timeout: requestTimeout}
	} else {
		cp := *c.http
		c.http = &cp
	}
	// A redirect is not followed: following a 307 or 308 sends a write's
	// body again, outside the retry policy, and the API does not redirect.
	// The redirect is returned as the response and fails the request.
	c.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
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
	Page    int `json:"page"`
	PerPage int `json:"per_page"`
	Count   int `json:"count"`
	// Cursor is the next page's cursor, on endpoints that page with one.
	Cursor string `json:"cursor"`
}

// Message is one entry of a response's errors.
type Message struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// WriteMode says whether a write may be sent again.
type WriteMode int

const (
	// Idempotent writes (PUT of a whole value, PATCH, DELETE) are sent
	// again like reads: sending the same body again gives the same result.
	Idempotent WriteMode = iota
	// NonIdempotent writes (creations and DNS batches) are sent again only
	// after 429, which says the request was not processed. A connection
	// error, a 5xx or a 2xx whose body cannot be read gives an *Error with
	// OutcomeUnknown.
	NonIdempotent
)

// Option changes one request.
type Option func(*request)

type request struct {
	header http.Header
}

// WithHeader sends a header with the request, such as the jurisdiction an
// R2 bucket is in.
func WithHeader(key, value string) Option {
	return func(r *request) {
		if r.header == nil {
			r.header = http.Header{}
		}
		r.header.Set(key, value)
	}
}

func options(opts []Option) request {
	var r request
	for _, o := range opts {
		o(&r)
	}
	return r
}

// Get reads one object and returns its result.
func (c *Client) Get(ctx context.Context, path string, opts ...Option) (json.RawMessage, error) {
	env, err := c.do(ctx, http.MethodGet, path, nil, Idempotent, options(opts))
	if err != nil {
		return nil, err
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
func (c *Client) List(ctx context.Context, path string, query url.Values, opts ...Option) ([]json.RawMessage, error) {
	req := options(opts)
	var all []json.RawMessage
	for page := 1; ; page++ {
		q := url.Values{}
		maps.Copy(q, query)
		q.Set("page", strconv.Itoa(page))
		q.Set("per_page", strconv.Itoa(perPage))
		env, err := c.do(ctx, http.MethodGet, path+"?"+q.Encode(), nil, Idempotent, req)
		if err != nil {
			return nil, err
		}
		var items []json.RawMessage
		if err := json.Unmarshal(env.Result, &items); err != nil {
			return nil, &IncompleteError{Path: path, Reason: fmt.Sprintf("page %d: result is not a list", page)}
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

// maxCursorPages bounds a cursor listing, so that a cursor that never ends
// does not hold the run.
const maxCursorPages = 1000

// ListCursor reads every page of a list endpoint that pages with a cursor
// instead of page numbers (R2's bucket list). The items are the list under
// field in each page's result. It reads the next page while result_info
// holds a cursor, and stops at the first page that holds none. A page that
// cannot be read, or a cursor that repeats, gives an *IncompleteError.
func (c *Client) ListCursor(ctx context.Context, path string, query url.Values, field string, opts ...Option) ([]json.RawMessage, error) {
	req := options(opts)
	var all []json.RawMessage
	cursor := ""
	seen := map[string]bool{}
	for page := 1; page <= maxCursorPages; page++ {
		q := url.Values{}
		maps.Copy(q, query)
		q.Set("per_page", strconv.Itoa(perPage))
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		env, err := c.do(ctx, http.MethodGet, path+"?"+q.Encode(), nil, Idempotent, req)
		if err != nil {
			return nil, err
		}
		var result map[string]json.RawMessage
		if err := json.Unmarshal(env.Result, &result); err != nil {
			return nil, &IncompleteError{Path: path, Reason: fmt.Sprintf("page %d: result is not an object", page)}
		}
		var items []json.RawMessage
		if raw, ok := result[field]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &items); err != nil {
				return nil, &IncompleteError{Path: path, Reason: fmt.Sprintf("page %d: %s is not a list", page, field)}
			}
		}
		all = append(all, items...)
		next := ""
		if env.ResultInfo != nil {
			next = env.ResultInfo.Cursor
		}
		if next == "" {
			return all, nil
		}
		if seen[next] {
			return nil, &IncompleteError{Path: path, Reason: "a cursor repeats"}
		}
		seen[next] = true
		cursor = next
	}
	return nil, &IncompleteError{Path: path, Reason: fmt.Sprintf("it has more than %d pages", maxCursorPages)}
}

// Write sends a write and returns its result.
func (c *Client) Write(ctx context.Context, method, path string, body any, mode WriteMode, opts ...Option) (json.RawMessage, error) {
	env, err := c.do(ctx, method, path, body, mode, options(opts))
	if err != nil {
		return nil, err
	}
	return env.Result, nil
}

// do sends a request, sends it again as the retry policy allows, and
// returns the decoded envelope of a successful response.
func (c *Client) do(ctx context.Context, method, path string, body any, mode WriteMode, req request) (*envelope, error) {
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("%s %s: body: %w", method, path, err)
		}
		payload = b
	}
	ref, err := url.Parse(path)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	target := c.base.ResolveReference(ref).String()
	// The path in errors leaves out the query, as the callers name it.
	name, _, _ := strings.Cut(path, "?")

	for attempt := 0; ; attempt++ {
		env, e := c.send(ctx, method, target, name, payload, mode, req)
		if e == nil {
			return env, nil
		}
		apiErr, ok := errors.AsType[*Error](e)
		if !ok {
			return nil, e // the context ended
		}
		wait, retry := c.retry(apiErr, mode, attempt)
		if !retry {
			return nil, apiErr
		}
		if wait > maxRetryAfter {
			apiErr.Cause = fmt.Errorf("the API asks to retry after %s, longer than cf-infra waits", wait)
			return nil, apiErr
		}
		if err := sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// retry decides whether a failed request is sent again, and after how
// long.
func (c *Client) retry(e *Error, mode WriteMode, attempt int) (time.Duration, bool) {
	if mode == NonIdempotent {
		if e.Status != http.StatusTooManyRequests || attempt >= maxRateLimitRetries {
			return 0, false
		}
	} else {
		if attempt >= c.maxRetries {
			return 0, false
		}
		switch {
		case e.Status == 0 && e.Cause != nil && !e.decode:
		case e.Status == http.StatusRequestTimeout, e.Status == http.StatusTooManyRequests, e.Status >= 500:
		default:
			// 409 is not retried: on the endpoints cf-infra writes it says the
			// object conflicts, which a second request does not change.
			return 0, false
		}
	}
	if d, ok := e.retryAfter(); ok {
		return d, true
	}
	d := min(c.wait<<attempt, 8*time.Second)
	if q := d / 4; q > 0 {
		d -= time.Duration(rand.Int64N(int64(q)))
	}
	return d, true
}

// send sends one request and classifies its response.
func (c *Client) send(ctx context.Context, method, target, name string, payload []byte, mode WriteMode, opts request) (*envelope, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, name, err)
	}
	if mode == NonIdempotent {
		// Without GetBody the transport cannot rewind the body, so it cannot
		// resend the request on its own (on some HTTP/2 stream errors, for
		// example). Only the 429 rule in do sends it again.
		req.GetBody = nil
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	maps.Copy(req.Header, opts.header)

	c.requests.Add(1)
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// The URL holds IDs and the query; the error names the path instead.
		if u, ok := errors.AsType[*url.Error](err); ok {
			err = u.Err
		}
		return nil, &Error{Method: method, Path: name, Cause: err, outcome: OutcomeUnknown}
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// The status arrived, the body did not: a write may have been applied.
		return nil, &Error{Method: method, Path: name, Status: res.StatusCode, Cause: fmt.Errorf("the response body cannot be read: %w", err), decode: true, outcome: unknownIfWrite(method), header: res.Header}
	}

	// 204 No Content has no body by definition; deleting a Worker custom
	// domain answers so.
	if res.StatusCode == http.StatusNoContent && len(bytes.TrimSpace(raw)) == 0 {
		return &envelope{Success: true}, nil
	}
	var env envelope
	decodeErr := json.Unmarshal(raw, &env)
	if res.StatusCode < 200 || res.StatusCode > 299 {
		e := &Error{Method: method, Path: name, Status: res.StatusCode, outcome: OutcomeRejected, header: res.Header}
		if decodeErr == nil {
			e.Errors = env.Errors
		}
		// A 5xx to a write may have been applied on the server.
		if res.StatusCode >= 500 {
			e.outcome = unknownIfWrite(method)
		}
		return nil, e
	}
	if decodeErr != nil {
		// A 2xx whose body is not the API's JSON: a write was likely applied.
		return nil, &Error{Method: method, Path: name, Status: res.StatusCode, Cause: fmt.Errorf("the response is not the API's JSON: %w", decodeErr), decode: true, outcome: unknownIfWrite(method), header: res.Header}
	}
	if !env.Success {
		return nil, &Error{Method: method, Path: name, Status: res.StatusCode, Errors: env.Errors, outcome: OutcomeRejected, header: res.Header}
	}
	return &env, nil
}

func unknownIfWrite(method string) Outcome {
	if method == http.MethodGet {
		return OutcomeRejected
	}
	return OutcomeUnknown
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
	// response, a 5xx, or a response that cannot be read).
	OutcomeUnknown
)

// Error is an error response, a response that cannot be read, or a request
// that got no response.
type Error struct {
	Method string
	Path   string
	// Status is the HTTP status; 0 when no response arrived.
	Status int
	Errors []Message
	// Cause is the transport error when no response arrived, or why the
	// response could not be read.
	Cause   error
	decode  bool
	outcome Outcome
	header  http.Header
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return fmt.Sprintf("%s %s: no response: %v", e.Method, e.Path, e.Cause)
	}
	s := fmt.Sprintf("%s %s: HTTP %d", e.Method, e.Path, e.Status)
	var msgs []string
	for _, m := range e.Errors {
		msgs = append(msgs, fmt.Sprintf("%s (code %d)", m.Message, m.Code))
	}
	if len(msgs) > 0 {
		s += ": " + strings.Join(msgs, "; ")
	}
	if e.Cause != nil {
		s += ": " + e.Cause.Error()
	}
	return s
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

// retryAfter reads Retry-After-Ms, then Retry-After in seconds or as an
// HTTP date.
func (e *Error) retryAfter() (time.Duration, bool) {
	if e.header == nil {
		return 0, false
	}
	// A value past what cf-infra waits is capped before the conversion,
	// which would overflow for a huge one.
	capped := func(n float64, unit time.Duration) time.Duration {
		if n*float64(unit) > float64(maxRetryAfter) {
			return maxRetryAfter + time.Second
		}
		return time.Duration(n * float64(unit))
	}
	if v := e.header.Get("Retry-After-Ms"); v != "" {
		if n, err := strconv.ParseFloat(v, 64); err == nil && n >= 0 {
			return capped(n, time.Millisecond), true
		}
	}
	if v := e.header.Get("Retry-After"); v != "" {
		if n, err := strconv.ParseFloat(v, 64); err == nil && n >= 0 {
			return capped(n, time.Second), true
		}
		if t, err := http.ParseTime(v); err == nil {
			return max(0, time.Until(t)), true
		}
	}
	return 0, false
}

// Describe says what err was for a person to read, without the request
// path, which holds account and zone IDs. A message an error is wrapped in
// is kept; the API error inside it is replaced by its status, codes and
// cause, with the identifiers in them masked (mask). Every API error shown
// to the user, or written to a file, goes through Describe.
func Describe(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if e, ok := errors.AsType[*Error](err); ok {
		out := strings.Replace(s, e.Error(), e.describe(), 1)
		if e.Path != "" && strings.Contains(out, e.Path) {
			// The wrapper did not print the error as it is; drop it.
			return e.describe()
		}
		return out
	}
	if e, ok := errors.AsType[*IncompleteError](err); ok {
		out := strings.Replace(s, e.Error(), "the listing is incomplete: "+e.Reason, 1)
		if e.Path != "" && strings.Contains(out, e.Path) {
			return "the listing is incomplete: " + e.Reason
		}
		return out
	}
	return s
}

// idPattern matches the identifiers Cloudflare uses: UUIDs (databases,
// Tunnels, Access objects) and 32 hexadecimal digits (accounts, zones,
// records).
var idPattern = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b|\b[0-9a-f]{32}\b`)

// idPlaceholder replaces an identifier in what the API says.
const idPlaceholder = "<id>"

// mask replaces the identifiers in text the API or the transport wrote: the
// account and zone IDs of the request path, and anything shaped like an
// ID. An API message can name what it refers to by ID ("The database
// <UUID> could not be found").
func (e *Error) mask(s string) string {
	parts := strings.Split(e.Path, "/")
	for i := 0; i+1 < len(parts); i++ {
		if (parts[i] == "accounts" || parts[i] == "zones") && parts[i+1] != "" {
			s = strings.ReplaceAll(s, parts[i+1], idPlaceholder)
		}
	}
	return idPattern.ReplaceAllString(s, idPlaceholder)
}

func (e *Error) describe() string {
	if e.Status == 0 {
		return e.mask(fmt.Sprintf("no response: %v", e.Cause))
	}
	var msgs []string
	for _, m := range e.Errors {
		msgs = append(msgs, fmt.Sprintf("%s (code %d)", e.mask(m.Message), m.Code))
	}
	s := fmt.Sprintf("HTTP %d", e.Status)
	if len(msgs) > 0 {
		s += ": " + strings.Join(msgs, "; ")
	}
	if e.Cause != nil {
		s += ": " + e.mask(e.Cause.Error())
	}
	if e.Status == http.StatusForbidden {
		s += ". The token may lack the permission"
	}
	return s
}

// IncompleteError says a listing could not be read whole.
type IncompleteError struct {
	Path   string
	Reason string
}

func (e *IncompleteError) Error() string {
	return fmt.Sprintf("GET %s: the listing is incomplete: %s", e.Path, e.Reason)
}
