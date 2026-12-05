package cf

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return New(Options{Token: "t", BaseURL: s.URL + "/", MaxRetries: 0, RetryWait: time.Millisecond})
}

func reply(w http.ResponseWriter, status int, v map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// TestListReadsEveryPage serves 107 items with total_count and total_pages
// as stale as the API reports them right after a write.
func TestListReadsEveryPage(t *testing.T) {
	const n = 2*perPage + 7
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		p, _ := strconv.Atoi(r.URL.Query().Get("page"))
		start := min((p-1)*perPage, n)
		end := min(start+perPage, n)
		items := make([]int, end-start)
		reply(w, 200, map[string]any{"success": true, "result": items, "result_info": map[string]any{"page": p, "count": len(items), "total_pages": 1, "total_count": 1}})
	})
	items, err := c.List(context.Background(), "x", nil)
	if err != nil || len(items) != n {
		t.Fatalf("got %d items, %v", len(items), err)
	}
}

func TestListFailsWhenAPageDisagreesWithItself(t *testing.T) {
	for name, info := range map[string]any{
		"no result_info":   nil,
		"count is not len": map[string]any{"page": 1, "count": 2},
		"smaller pages":    map[string]any{"page": 1, "count": 1, "per_page": 20},
	} {
		c := serve(t, func(w http.ResponseWriter, r *http.Request) {
			body := map[string]any{"success": true, "result": []int{1}}
			if info != nil {
				body["result_info"] = info
			}
			reply(w, 200, body)
		})
		_, err := c.List(context.Background(), "x", nil)
		if _, ok := errors.AsType[*IncompleteError](err); !ok {
			t.Errorf("%s: want an incomplete listing, got %v", name, err)
		}
	}
}

func TestNonIdempotentWrites(t *testing.T) {
	var calls atomic.Int32
	status := 0
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if status == 429 && n == 1 {
			reply(w, 429, map[string]any{"success": false, "errors": []any{map[string]any{"code": 10000, "message": "rate limited"}}})
			return
		}
		if status >= 400 && status != 429 {
			reply(w, status, map[string]any{"success": false, "errors": []any{map[string]any{"code": 81058, "message": "dup"}}})
			return
		}
		reply(w, 200, map[string]any{"success": true, "result": map[string]any{}})
	})
	ctx := context.Background()

	status = 429
	if _, err := c.Write(ctx, "POST", "x", map[string]any{}, NonIdempotent); err != nil || calls.Load() != 2 {
		t.Errorf("429 is sent again: err=%v calls=%d", err, calls.Load())
	}

	calls.Store(0)
	status = 502
	_, err := c.Write(ctx, "POST", "x", map[string]any{}, NonIdempotent)
	var e *Error
	if !errors.As(err, &e) || e.Outcome() != OutcomeUnknown || calls.Load() != 1 {
		t.Errorf("a 5xx is unknown and not sent again: %v calls=%d", err, calls.Load())
	}

	calls.Store(0)
	status = 400
	_, err = c.Write(ctx, "POST", "x", map[string]any{}, NonIdempotent)
	if !errors.As(err, &e) || e.Outcome() != OutcomeRejected || !e.HasCode(81058) {
		t.Errorf("a 4xx is rejected with its code: %v", err)
	}
}

func TestNoResponseIsUnknown(t *testing.T) {
	c := New(Options{Token: "t", BaseURL: "http://127.0.0.1:1/", MaxRetries: 0})
	_, err := c.Write(context.Background(), "POST", "x", map[string]any{}, NonIdempotent)
	var e *Error
	if !errors.As(err, &e) || e.Status != 0 || e.Outcome() != OutcomeUnknown {
		t.Fatalf("got %v", err)
	}
}

// script answers each request with the next of steps and records what it
// was sent.
type script struct {
	t      *testing.T
	steps  []func(w http.ResponseWriter)
	bodies []string
	header []http.Header
}

func (s *script) client(retries int) *Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.bodies = append(s.bodies, string(b))
		s.header = append(s.header, r.Header.Clone())
		if len(s.steps) == 0 {
			s.t.Errorf("unexpected request %d", len(s.bodies))
			w.WriteHeader(500)
			return
		}
		step := s.steps[0]
		s.steps = s.steps[1:]
		step(w)
	}))
	s.t.Cleanup(srv.Close)
	return New(Options{Token: "secret", BaseURL: srv.URL, MaxRetries: retries, RetryWait: time.Millisecond})
}

func status(code int, body string, header ...string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
}

const ok200 = `{"success":true,"errors":[],"result":{"id":"x"}}`

func TestReadsAreRetried(t *testing.T) {
	s := &script{t: t, steps: []func(http.ResponseWriter){status(503, "<html>bad gateway</html>"), status(429, "", "Retry-After", "0"), status(200, ok200)}}
	if _, err := s.client(2).Get(context.Background(), "zones/z"); err != nil || len(s.bodies) != 3 {
		t.Fatalf("a read is retried after 5xx and 429: %v, %d requests", err, len(s.bodies))
	}
	h := s.header[0]
	if h.Get("Authorization") != "Bearer secret" || h.Get("User-Agent") != "cf-infra" {
		t.Errorf("headers: %v", h)
	}
}

func TestReadRetriesAreBounded(t *testing.T) {
	s := &script{t: t, steps: []func(http.ResponseWriter){status(503, ""), status(503, ""), status(503, "")}}
	_, err := s.client(2).Get(context.Background(), "zones/z")
	if e, ok := errors.AsType[*Error](err); !ok || e.Status != 503 || len(s.bodies) != 3 {
		t.Fatalf("got %v after %d requests", err, len(s.bodies))
	}
}

func TestConflictIsNotRetried(t *testing.T) {
	s := &script{t: t, steps: []func(http.ResponseWriter){status(409, `{"success":false,"errors":[{"code":1000,"message":"conflict"}]}`)}}
	_, err := s.client(2).Write(context.Background(), "PUT", "x", map[string]any{"a": 1}, Idempotent)
	if e, ok := errors.AsType[*Error](err); !ok || !e.HasCode(1000) || e.Outcome() != OutcomeRejected || len(s.bodies) != 1 {
		t.Fatalf("got %v after %d requests", err, len(s.bodies))
	}
}

func TestNonIdempotentWriteResendsTheSameBodyAfter429(t *testing.T) {
	s := &script{t: t, steps: []func(http.ResponseWriter){status(429, "<html>error code: 1015</html>", "Retry-After-Ms", "1"), status(200, ok200)}}
	if _, err := s.client(2).Write(context.Background(), "POST", "x", map[string]any{"a": 1}, NonIdempotent); err != nil {
		t.Fatal(err)
	}
	if len(s.bodies) != 2 || s.bodies[0] != s.bodies[1] || s.bodies[0] != `{"a":1}` {
		t.Errorf("bodies %q", s.bodies)
	}
}

func TestUnreadableSuccessIsUnknownForWrites(t *testing.T) {
	s := &script{t: t, steps: []func(http.ResponseWriter){status(200, "<html>ok</html>")}}
	_, err := s.client(2).Write(context.Background(), "POST", "x", map[string]any{}, NonIdempotent)
	e, ok := errors.AsType[*Error](err)
	if !ok || e.Status != 200 || e.Outcome() != OutcomeUnknown || !strings.Contains(e.Error(), "not the API's JSON") {
		t.Fatalf("got %v", err)
	}
}

func TestLongRetryAfterFails(t *testing.T) {
	s := &script{t: t, steps: []func(http.ResponseWriter){status(429, "", "Retry-After", "3600")}}
	_, err := s.client(2).Get(context.Background(), "x")
	if err == nil || !strings.Contains(err.Error(), "longer than cf-infra waits") || len(s.bodies) != 1 {
		t.Fatalf("got %v after %d requests", err, len(s.bodies))
	}
}

func TestCancelDuringWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &script{t: t, steps: []func(http.ResponseWriter){func(w http.ResponseWriter) { cancel(); status(429, "", "Retry-After", "30")(w) }}}
	_, err := s.client(2).Get(ctx, "x")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

// TestEnvironmentIsNotRead checks that only Options configure the client:
// an SDK once read CLOUDFLARE_BASE_URL and CLOUDFLARE_API_KEY (ADR-010).
func TestEnvironmentIsNotRead(t *testing.T) {
	t.Setenv("CLOUDFLARE_BASE_URL", "http://127.0.0.1:1/")
	t.Setenv("CLOUDFLARE_API_KEY", "legacy")
	t.Setenv("CLOUDFLARE_EMAIL", "someone@example.com")
	if c := New(Options{Token: "t"}); c.base.String() != DefaultBaseURL {
		t.Errorf("base URL %s", c.base)
	}
	s := &script{t: t, steps: []func(http.ResponseWriter){status(200, ok200)}}
	if _, err := s.client(0).Get(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if h := s.header[0]; h.Get("X-Auth-Key") != "" || h.Get("X-Auth-Email") != "" {
		t.Errorf("legacy auth headers were sent: %v", h)
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	for _, mode := range []WriteMode{NonIdempotent, Idempotent} {
		s := &script{t: t, steps: []func(http.ResponseWriter){status(307, "", "Location", "/elsewhere")}}
		_, err := s.client(0).Write(context.Background(), "PUT", "x", map[string]any{"a": 1}, mode)
		if e, ok := errors.AsType[*Error](err); !ok || e.Status != 307 || len(s.bodies) != 1 {
			t.Fatalf("mode %d: a redirected write is sent once and fails: %v, %d requests", mode, err, len(s.bodies))
		}
	}
}

func TestHugeRetryAfterFails(t *testing.T) {
	for _, v := range []string{"1e30", "Inf"} {
		s := &script{t: t, steps: []func(http.ResponseWriter){status(429, "", "Retry-After", v)}}
		if _, err := s.client(2).Get(context.Background(), "x"); err == nil || len(s.bodies) != 1 {
			t.Errorf("Retry-After %s: %v after %d requests", v, err, len(s.bodies))
		}
	}
}

// TestListCursorReadsEveryPage serves pages chained by cursors, and needs
// the header a request option sets.
func TestListCursorReadsEveryPage(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("cf-r2-jurisdiction") != "eu" {
			reply(w, 400, map[string]any{"success": false, "errors": []any{map[string]any{"code": 1, "message": "no header"}}})
			return
		}
		next := map[string]string{"": "a", "a": "b", "b": ""}[r.URL.Query().Get("cursor")]
		info := map[string]any{"per_page": perPage}
		if next != "" {
			info["cursor"] = next
		}
		reply(w, 200, map[string]any{"success": true, "result": map[string]any{"items": []int{1, 2}}, "result_info": info})
	})
	items, err := c.ListCursor(context.Background(), "x", nil, "items", WithHeader("cf-r2-jurisdiction", "eu"))
	if err != nil || len(items) != 6 {
		t.Fatalf("got %d items, %v", len(items), err)
	}
}

func TestListCursorFailsOnARepeatedCursor(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"success": true, "result": map[string]any{"items": []int{1}}, "result_info": map[string]any{"cursor": "same"}})
	})
	_, err := c.ListCursor(context.Background(), "x", nil, "items")
	if _, ok := errors.AsType[*IncompleteError](err); !ok {
		t.Errorf("want an incomplete listing, got %v", err)
	}
}

// TestDescribeLeavesThePathOut checks that a described error keeps the
// message it is wrapped in and drops the request path, which holds IDs.
func TestDescribeLeavesThePathOut(t *testing.T) {
	apiErr := &Error{Method: "GET", Path: "accounts/acc-1/r2/buckets/x/cors", Status: 403, Errors: []Message{{Code: 10000, Message: "denied"}}}
	inc := &IncompleteError{Path: "accounts/acc-1/r2/buckets", Reason: "a cursor repeats"}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{apiErr, "HTTP 403: denied (code 10000). The token may lack the permission"},
		{fmt.Errorf("it could not be read back: %w", apiErr), "it could not be read back: HTTP 403: denied (code 10000). The token may lack the permission"},
		{fmt.Errorf("listed: %w", inc), "listed: the listing is incomplete: a cursor repeats"},
		{fmt.Errorf("odd: %v %w", apiErr.Path, apiErr), "HTTP 403: denied (code 10000). The token may lack the permission"},
	} {
		if got := Describe(tc.err); got != tc.want {
			t.Errorf("Describe(%q) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

// TestDescribeMasksIDs checks that identifiers in what the API says are
// masked: UUIDs, 32-digit hexadecimal IDs, and the account and zone IDs of
// the request path, in any kind of error.
func TestDescribeMasksIDs(t *testing.T) {
	const (
		account = "0123456789abcdef0123456789ABCDEF"
		uuid    = "4f1b2c3d-1111-4aaa-8bbb-0123456789ab"
	)
	for _, tc := range []struct {
		err  *Error
		want string
	}{
		{&Error{Method: "PATCH", Path: "accounts/acc-1/d1/database/" + uuid, Status: 404, Errors: []Message{{Code: 7404, Message: "The database " + uuid + " could not be found"}}},
			"HTTP 404: The database <id> could not be found (code 7404)"},
		{&Error{Method: "GET", Path: "accounts/acc-1/d1/database/app", Status: 400, Errors: []Message{{Code: 1, Message: "account acc-1 and " + account}}},
			"HTTP 400: account <id> and <id> (code 1)"},
		{&Error{Method: "GET", Path: "zones/zone-9/dns_records", Status: 500, Cause: fmt.Errorf("zone zone-9 record %s", strings.ToLower(account))},
			"HTTP 500: zone <id> record <id>"},
		{&Error{Method: "POST", Path: "accounts/acc-1/cfd_tunnel", Cause: fmt.Errorf("reset for tunnel %s", uuid)},
			"no response: reset for tunnel <id>"},
		// A name that is not an ID is kept.
		{&Error{Method: "GET", Path: "accounts/acc-1/d1/database/app", Status: 404, Errors: []Message{{Code: 7404, Message: "The database app could not be found"}}},
			"HTTP 404: The database app could not be found (code 7404)"},
	} {
		got := Describe(fmt.Errorf("it failed: %w", tc.err))
		if got != "it failed: "+tc.want {
			t.Errorf("Describe = %q, want %q", got, "it failed: "+tc.want)
		}
	}
}

// TestNoContent checks that a 204 with no body is a success.
func TestNoContent(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	if _, err := c.Write(context.Background(), http.MethodDelete, "x", nil, Idempotent); err != nil {
		t.Fatal(err)
	}
}
