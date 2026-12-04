package dns

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cf"
)

func TestFetchRejectsARecordListedTwice(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := map[string]any{"id": "r1", "type": "A", "name": "a.example.com", "content": "192.0.2.1", "ttl": 1}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": []any{rec, rec}, "result_info": map[string]any{"page": 1, "count": 2}})
	}))
	defer s.Close()
	c := cf.New(cf.Options{Token: "t", BaseURL: s.URL + "/", MaxRetries: 0})
	_, err := Fetch(context.Background(), c, "z")
	if err == nil || !strings.Contains(err.Error(), "listed twice") {
		t.Fatalf("got %v", err)
	}
}
