package infra

import (
	"context"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/write"
)

// batchResultList returns one list of a batch response (deletes, patches
// or posts).
func batchResultList(result any, key string) []any {
	m, _ := result.(map[string]any)
	l, _ := m[key].([]any)
	return l
}

// firstBatchResult is the first record of a batch response's list.
func firstBatchResult(result any, key string) map[string]any {
	m, _ := batchResultList(result, key)[0].(map[string]any)
	return m
}

// TestDNSBatchResponseMismatch checks that a batch response that does not
// match what the plan predicted is reported as Mismatched, with the count or
// the field that differs: the batch is stored as sent, and the response is
// read back (ADR-005).
func TestDNSBatchResponseMismatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(m map[string]any)
		want   []string
	}{
		{"delete missing", func(m map[string]any) { m["deletes"] = []any{} }, []string{"0 records deleted, 1 planned"}},
		{"patch missing", func(m map[string]any) { m["patches"] = []any{} }, []string{"0 records changed, 1 planned"}},
		{"post missing", func(m map[string]any) { m["posts"] = []any{} }, []string{"0 records created, 1 planned"}},
		{"patch of another record", func(m map[string]any) {
			firstBatchResult(m, "patches")["id"] = "other-record"
		}, []string{"record other-record was changed but not planned"}},
		{"patched ttl", func(m map[string]any) {
			firstBatchResult(m, "patches")["ttl"] = float64(1)
		}, []string{"A a.example.com: ttl is 1, predicted 600"}},
		{"created content and comment", func(m map[string]any) {
			p := firstBatchResult(m, "posts")
			p["content"] = "192.0.2.99"
			p["comment"] = "changed"
		}, []string{"A n.example.com: content is 192.0.2.99, predicted 192.0.2.9", "A n.example.com: comment is changed, predicted "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			w.addRecord(cffake.Record{Type: "A", Name: "a.example.com", Content: "192.0.2.1", TTL: 300})
			w.addRecord(cffake.Record{Type: "A", Name: "d.example.com", Content: "192.0.2.4", TTL: 1})
			w.addRecord(cffake.Record{Type: "A", Name: "d.example.com", Content: "192.0.2.5", TTL: 1})
			w.manifest(header(`spec:
  records:
    - { name: a, type: A, content: 192.0.2.1, ttl: 600 }
    - { name: d, type: A, content: 192.0.2.4 }
    - { name: n, type: A, content: 192.0.2.9 }
`))
			res := w.plan()
			w.mustContain("Plan: + 1 to create")
			fake.ResponseHook = func(method, path string, result any) {
				if m, ok := result.(map[string]any); ok && strings.HasSuffix(path, "/dns_records/batch") {
					tc.mutate(m)
				}
			}
			results, err := w.engine().Apply(context.Background(), res)
			if err == nil || stoppedWith(results[0]) != write.Mismatched {
				t.Fatalf("want a mismatched batch, got %v\n%s", err, w.out.String())
			}
			w.mustContain(tc.want...)
			// The batch was stored as sent: only the response said otherwise.
			if len(fake.Writes()) != 1 {
				t.Errorf("writes: %v", fake.Writes())
			}
		})
	}
}

// TestDNSEmptyBatchIsNotSent checks that a zone whose records need no
// change sends no batch, even when it has settings to write.
func TestDNSEmptyBatchIsNotSent(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.addRecord(cffake.Record{Type: "A", Name: "a.example.com", Content: "192.0.2.1", TTL: 1})
	w.b.setSetting(t, "http3", "on")
	w.manifest(header("spec:\n  settings: { http3: off }\n  records:\n    - { name: a, type: A, content: 192.0.2.1 }\n"))
	res := w.plan()
	w.applyOK(res)
	for _, x := range fake.Writes() {
		if strings.Contains(x, "batch") {
			t.Errorf("a batch was sent: %v", fake.Writes())
		}
	}
}

// TestSettingResponseMismatch checks that a setting PATCH whose response
// holds another value, or a value that is not a string, is Mismatched, and
// that the setting was stored as sent.
func TestSettingResponseMismatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		want  string
	}{
		{"another value", "off", `http3 is "off", sent "off"`},
		{"not a string", float64(7), "http3 is 7, sent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			w.b.setSetting(t, "http3", "off")
			w.manifest(header("spec:\n  settings: { http3: on }\n"))
			res := w.plan()
			fake.ResponseHook = func(method, path string, result any) {
				if m, ok := result.(map[string]any); ok && strings.HasSuffix(path, "/settings/http3") {
					m["value"] = tc.value
				}
			}
			results, err := w.engine().Apply(context.Background(), res)
			if err == nil || stoppedWith(results[0]) != write.Mismatched {
				t.Fatalf("want a mismatched setting, got %v\n%s", err, w.out.String())
			}
			if got := w.b.setting(t, "http3"); got != "on" {
				t.Errorf("the setting is %s, want it stored as sent", got)
			}
		})
	}
}

// TestSettingNotAString checks that a zone setting whose remote value is
// not a string (a nested object, as some settings are) leaves the zone out
// of the plan with a message, before anything is sent.
func TestSettingNotAString(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.fakeZone().Settings["http3"] = cffake.Setting{Editable: true, Raw: map[string]any{"a": 1}}
	w.manifest(header("spec:\n  settings: { http3: off }\n"))
	w.planFails("zone setting http3 holds", "not a string value cf-infra can compare")
	if len(fake.Writes()) != 0 {
		t.Errorf("plan wrote: %v", fake.Writes())
	}
}

// TestCreateShowsWrittenFields checks that a new record shows the TTL and
// comment the manifest writes, and that the plan after apply is empty.
func TestCreateShowsWrittenFields(t *testing.T) {
	w := newWorld(t)
	w.fake()
	w.manifest(header("spec:\n  records:\n    - { name: a, type: A, content: 192.0.2.1, ttl: 300, comment: hello }\n"))
	res := w.plan()
	w.mustContain("ttl", "300", "comment", `"hello"`)
	w.applyOK(res)
	w.planIsEmpty()
}

// TestImportAccessServiceTokensUnreadable checks that a policy that names a
// service token the token cannot list is left out with the reason, and the
// rest of the file is written.
func TestImportAccessServiceTokensUnreadable(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	tok := fake.AddServiceToken(account, "ci")
	fake.AddPolicy(account, map[string]any{"name": "ci", "decision": "non_identity",
		"include": []any{map[string]any{"service_token": map[string]any{"token_id": tok}}}})
	fake.AddPolicy(account, map[string]any{"name": "office", "decision": "allow",
		"include": []any{map[string]any{"ip": map[string]any{"ip": "192.0.2.0/24"}}}})
	fake.TokensStatus = 403
	res := w.importTargets("access")
	if len(res.Errors) > 0 {
		t.Fatalf("import: %v", res.Errors)
	}
	f := w.file("access.yaml")
	if !strings.Contains(f, "its service tokens cannot be read") {
		t.Errorf("access.yaml:\n%s", f)
	}
}
