package cf

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return New(Options{Token: "t", BaseURL: s.URL + "/", MaxRetries: 0, RateLimitWait: time.Millisecond})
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
