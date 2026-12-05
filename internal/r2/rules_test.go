package r2

import (
	"reflect"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/manifest"
)

func TestUnknownKeys(t *testing.T) {
	rules := []any{
		map[string]any{"id": "a", "enabled": true, "conditions": map[string]any{"prefix": "", "tag": "x"},
			"storageClassTransitions": []any{map[string]any{"condition": map[string]any{"type": "Age", "maxAge": 1.0, "unit": "s"}, "storageClass": "InfrequentAccess"}},
			"newAction":               map[string]any{}},
	}
	got := unknownKeys(rules, lifecycleSchema)
	want := []string{"conditions.tag", "new_action", "storage_class_transitions.condition.unit"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("unknownKeys = %v", got)
	}
}

// TestSameRules checks how rules compare: lifecycle rules by id whatever
// their order, a date as a time, CORS rules in order, and no CORS rules as
// an empty list.
func TestSameRules(t *testing.T) {
	date := func(id, d string) any {
		return map[string]any{"id": id, "enabled": true, "conditions": map[string]any{},
			"deleteObjectsTransition": map[string]any{"condition": map[string]any{"type": "Date", "date": d}}}
	}
	if !sameRules([]any{date("z", "2030-01-01T09:00:00+09:00"), date("a", "2030-01-01T00:00:00Z")},
		[]any{date("a", "2030-01-01T00:00:00.000Z"), date("z", "2030-01-01T00:00:00.000Z")}, true) {
		t.Error("lifecycle rules in another order, with dates in another form, differ")
	}
	a, b := map[string]any{"allowed": map[string]any{"origins": []any{"a"}}}, map[string]any{"allowed": map[string]any{"origins": []any{"b"}}}
	if sameRules([]any{a, b}, []any{b, a}, false) {
		t.Error("CORS rules in another order are the same")
	}
	if !sameRules(nil, []any{}, false) {
		t.Error("no rules and an empty list differ")
	}
}

// TestFromAPI checks that rules read back are written as a manifest's rules
// that turn into the same API rules, and that what cannot be is refused.
func TestFromAPI(t *testing.T) {
	lifecycle := []any{defaultRule(), map[string]any{"id": "x", "enabled": false, "conditions": map[string]any{"prefix": "tmp/"},
		"storageClassTransitions": []any{map[string]any{"condition": map[string]any{"type": "Date", "date": "2030-01-01T00:00:00.000Z"}, "storageClass": "InfrequentAccess"}}}}
	rules, why := LifecycleFromAPI(lifecycle)
	if why != "" || len(rules) != 2 || !sameRules(LifecycleRules(rules), lifecycle, true) {
		t.Fatalf("lifecycle: %v %q", rules, why)
	}
	cors := []any{map[string]any{"id": "web", "allowed": map[string]any{"origins": []any{"*"}, "methods": []any{"GET"}, "headers": []any{}}, "maxAgeSeconds": 60.0}}
	if got, why := CORSFromAPI(cors); why != "" || !sameRules(CORSRules(got), cors, false) {
		t.Fatalf("cors: %v %q", got, why)
	}
	for _, bad := range [][]any{
		{map[string]any{"allowed": map[string]any{"origins": []any{"*"}}, "maxAgeSeconds": 1.5}},
		{map[string]any{"allowed": map[string]any{"origins": []any{1.0}}}},
		{map[string]any{"allowed": map[string]any{"origins": []any{"*"}}, "extra": true}},
	} {
		if _, why := CORSFromAPI(bad); why == "" {
			t.Errorf("%v is written", bad)
		}
	}
	if _, why := LifecycleFromAPI([]any{map[string]any{"id": "x", "enabled": true}}); why == "" {
		t.Error("a rule without conditions is written")
	}
}

// TestBuildCreate checks the plan of a new bucket: the default lifecycle
// rule's removal shows under the creation, and r2.dev left disabled sends
// nothing.
func TestBuildCreate(t *testing.T) {
	off, hint := false, "weur"
	p := Build(Input{Name: "images", Jurisdiction: Default, Spec: manifest.R2BucketSpec{
		LocationHint: &hint, ManagedDomain: &manifest.R2ManagedDomain{Enabled: &off}, Lifecycle: &[]manifest.LifecycleRule{},
	}})
	if !p.Create || p.ManagedDomain != nil || p.Lifecycle == nil || p.LocationHint != "weur" {
		t.Fatalf("plan: %+v", p)
	}
	var lines []string
	for _, l := range p.Lines {
		for _, r := range l.Rules {
			lines = append(lines, r.Op+" "+r.ID)
		}
	}
	if strings.Join(lines, ",") != "- "+DefaultRuleID {
		t.Errorf("rules: %v", lines)
	}
	if c, u, d := p.Counts(); c != 1 || u != 0 || d != 0 {
		t.Errorf("counts: %d %d %d", c, u, d)
	}
}
