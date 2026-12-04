// Package access plans and applies Access policies and applications.
//
// An update reads the object, changes only the fields the manifest writes
// and sends the whole object back, since the API replaces the object on PUT:
// a field left out goes back to its default (ADR-005). Just before
// sending, the object is read again and compared with what plan read; if
// it changed, nothing is sent.
package access

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strings"

	"github.com/babarot/cf-infra/internal/cf"
)

// Object is an Access policy or application as the API returns it.
type Object struct {
	ID   string
	Name string
	Raw  map[string]any
}

// FetchPolicies lists an account's reusable policies.
func FetchPolicies(ctx context.Context, c *cf.Client, accountID string) ([]Object, error) {
	return fetch(ctx, c, policiesPath(accountID))
}

// FetchApplications lists an account's applications.
func FetchApplications(ctx context.Context, c *cf.Client, accountID string) ([]Object, error) {
	return fetch(ctx, c, appsPath(accountID))
}

func policiesPath(accountID string) string { return "accounts/" + accountID + "/access/policies" }
func appsPath(accountID string) string     { return "accounts/" + accountID + "/access/apps" }

func fetch(ctx context.Context, c *cf.Client, path string) ([]Object, error) {
	items, err := c.List(ctx, path, url.Values{})
	if err != nil {
		return nil, err
	}
	out := make([]Object, 0, len(items))
	for _, raw := range items {
		o, err := decode(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, nil
}

func decode(raw json.RawMessage) (Object, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return Object{}, fmt.Errorf("an Access object cannot be read: %w", err)
	}
	id, _ := m["id"].(string)
	name, _ := m["name"].(string)
	if id == "" {
		return Object{}, fmt.Errorf("an Access object has no id")
	}
	return Object{ID: id, Name: name, Raw: m}, nil
}

// byName returns the objects named name.
func byName(objs []Object, name string) []Object {
	var out []Object
	for _, o := range objs {
		if o.Name == name {
			out = append(out, o)
		}
	}
	return out
}

// volatile are fields that change without a write cf-infra makes, and are
// left out when objects are compared.
var volatile = map[string]bool{"updated_at": true, "app_count": true}

// differences lists the top-level fields where got differs from want. A
// field only one side has is skipped: the list and the read of one object
// may not return the same set of fields. fold, when set, rewrites both
// values of a field before they are compared.
func differences(want, got map[string]any, fold func(key string, v any) any) []string {
	var out []string
	for k, w := range want {
		g, ok := got[k]
		if !ok || volatile[k] {
			continue
		}
		if fold != nil {
			w, g = fold(k, w), fold(k, g)
		}
		if !reflect.DeepEqual(w, g) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// subsetDifferences lists the fields of want that got does not hold.
func subsetDifferences(want, got map[string]any, fold func(key string, v any) any) []string {
	var out []string
	for k, w := range want {
		if volatile[k] {
			continue
		}
		g := got[k]
		if fold != nil {
			w, g = fold(k, w), fold(k, g)
		}
		if !reflect.DeepEqual(normalize(w), normalize(g)) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// normalize turns a value into the form JSON decoding gives, so that a
// value built in Go compares equal to the same value read from a response.
func normalize(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func clone(m map[string]any) map[string]any {
	out, _ := normalize(m).(map[string]any)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

// show is how a value reads in the plan.
func show(v any) string {
	switch x := v.(type) {
	case nil:
		return "(none)"
	case string:
		return x
	case bool:
		return fmt.Sprint(x)
	case []string:
		return "[" + strings.Join(x, ", ") + "]"
	}
	b, _ := json.Marshal(v)
	return string(b)
}
