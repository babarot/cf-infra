package r2

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/babarot/cf-infra/internal/manifest"
)

// A manifest's rules are compared with the API's by turning them back into
// the API's JSON (camelCase), so that a rule is compared as the API holds
// it, field by field (ADR-008).

// DefaultRuleID is the id of the lifecycle rule the API gives a new bucket.
const DefaultRuleID = "Default Multipart Abort Rule"

// defaultRule is the lifecycle rule a new bucket reads with, as measured:
// multipart uploads are aborted after 7 days.
func defaultRule() map[string]any {
	return map[string]any{
		"id": DefaultRuleID, "enabled": true, "conditions": map[string]any{},
		"abortMultipartUploadsTransition": map[string]any{"condition": map[string]any{"type": "Age", "maxAge": float64(604800)}},
	}
}

// schema lists the keys cf-infra knows in a rule, with the keys of the
// objects under them. A list's items take the schema of the list's key.
type schema map[string]schema

var corsSchema = schema{
	"id":            nil,
	"allowed":       {"origins": nil, "methods": nil, "headers": nil},
	"exposeHeaders": nil,
	"maxAgeSeconds": nil,
}

var conditionSchema = schema{"type": nil, "maxAge": nil, "date": nil}

var lifecycleSchema = schema{
	"id":                              nil,
	"enabled":                         nil,
	"conditions":                      {"prefix": nil},
	"deleteObjectsTransition":         {"condition": conditionSchema},
	"abortMultipartUploadsTransition": {"condition": conditionSchema},
	"storageClassTransitions":         {"condition": conditionSchema, "storageClass": nil},
}

// unknownKeys lists the keys of rules that cf-infra does not know, as
// paths ("allowed.credentials"), sorted and once each.
func unknownKeys(rules []any, s schema) []string {
	seen := map[string]bool{}
	var walk func(v any, s schema, path string)
	walk = func(v any, s schema, path string) {
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				sub, ok := s[k]
				p := strings.TrimPrefix(path+"."+snake(k), ".")
				if !ok {
					seen[p] = true
					continue
				}
				if sub != nil {
					walk(child, sub, p)
				}
			}
		case []any:
			for _, item := range x {
				walk(item, s, path)
			}
		}
	}
	walk(rules, s, "")
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// CORSRules returns rules in the API's form.
func CORSRules(rules []manifest.CORSRule) []any {
	out := make([]any, 0, len(rules))
	for _, r := range rules {
		m := map[string]any{}
		if r.ID != nil {
			m["id"] = *r.ID
		}
		allowed := map[string]any{}
		putList(allowed, "origins", r.Allowed.Origins)
		putList(allowed, "methods", r.Allowed.Methods)
		putList(allowed, "headers", r.Allowed.Headers)
		m["allowed"] = allowed
		putList(m, "exposeHeaders", r.ExposeHeaders)
		if r.MaxAgeSeconds != nil {
			m["maxAgeSeconds"] = float64(*r.MaxAgeSeconds)
		}
		out = append(out, m)
	}
	return out
}

func putList(m map[string]any, key string, l *[]string) {
	if l == nil {
		return
	}
	items := make([]any, len(*l))
	for i, s := range *l {
		items[i] = s
	}
	m[key] = items
}

// LifecycleRules returns rules in the API's form. A date is sent in UTC.
func LifecycleRules(rules []manifest.LifecycleRule) []any {
	out := make([]any, 0, len(rules))
	for _, r := range rules {
		m := map[string]any{"id": r.ID}
		if r.Enabled != nil {
			m["enabled"] = *r.Enabled
		}
		if r.Conditions != nil {
			c := map[string]any{}
			if r.Conditions.Prefix != nil {
				c["prefix"] = *r.Conditions.Prefix
			}
			m["conditions"] = c
		}
		if t := r.DeleteObjectsTransition; t != nil {
			m["deleteObjectsTransition"] = map[string]any{"condition": conditionJSON(t.Condition)}
		}
		if t := r.AbortMultipartUploadsTransition; t != nil {
			m["abortMultipartUploadsTransition"] = map[string]any{"condition": conditionJSON(t.Condition)}
		}
		if r.StorageClassTransitions != nil {
			list := []any{}
			for _, t := range *r.StorageClassTransitions {
				list = append(list, map[string]any{"condition": conditionJSON(t.Condition), "storageClass": t.StorageClass})
			}
			m["storageClassTransitions"] = list
		}
		out = append(out, m)
	}
	return out
}

func conditionJSON(c *manifest.LifecycleCondition) any {
	if c == nil {
		return nil
	}
	m := map[string]any{"type": c.Type}
	if c.MaxAge != nil {
		m["maxAge"] = float64(*c.MaxAge)
	}
	if c.Date != nil {
		d := *c.Date
		if t, err := time.Parse(time.RFC3339, d); err == nil {
			d = t.UTC().Format(time.RFC3339)
		}
		m["date"] = d
	}
	return m
}

// dateLayout is how the API returns a date: UTC with milliseconds.
const dateLayout = "2006-01-02T15:04:05.000Z"

// canonical returns rules as the API holds them, for comparison: JSON
// values (numbers as float64), every date in the API's form, and, for
// lifecycle rules, sorted by id, since the API sorts them. nil and an
// empty list are the same.
func canonical(rules []any, byID bool) []any {
	out, _ := normalize(rules).([]any)
	if len(out) == 0 {
		return []any{}
	}
	var fix func(v any)
	fix = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				if s, ok := child.(string); ok && k == "date" {
					if t, err := time.Parse(time.RFC3339, s); err == nil {
						x[k] = t.UTC().Format(dateLayout)
					}
					continue
				}
				fix(child)
			}
		case []any:
			for _, item := range x {
				fix(item)
			}
		}
	}
	fix(out)
	if byID {
		sort.SliceStable(out, func(i, j int) bool { return ruleID(out[i]) < ruleID(out[j]) })
	}
	return out
}

// sameRules reports whether two lists of rules are the same as the API
// holds them.
func sameRules(a, b []any, byID bool) bool {
	return reflect.DeepEqual(canonical(a, byID), canonical(b, byID))
}

func ruleID(v any) string {
	m, _ := v.(map[string]any)
	id, _ := m["id"].(string)
	return id
}

func normalize(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

// CORSFromAPI turns rules read from the API into a manifest's rules, or
// says why they cannot be written so that plan agrees with them.
func CORSFromAPI(rules []any) ([]manifest.CORSRule, string) {
	if keys := unknownKeys(rules, corsSchema); len(keys) > 0 {
		return nil, "they have fields cf-infra does not know: " + strings.Join(keys, ", ")
	}
	var out []manifest.CORSRule
	for _, x := range rules {
		m, _ := x.(map[string]any)
		var r manifest.CORSRule
		ok := true
		if v, has := m["id"]; has {
			s, isString := v.(string)
			r.ID, ok = &s, ok && isString
		}
		allowed, _ := m["allowed"].(map[string]any)
		var good bool
		r.Allowed.Origins, good = stringList(allowed, "origins")
		ok = ok && good
		r.Allowed.Methods, good = stringList(allowed, "methods")
		ok = ok && good
		r.Allowed.Headers, good = stringList(allowed, "headers")
		ok = ok && good
		r.ExposeHeaders, good = stringList(m, "exposeHeaders")
		ok = ok && good
		r.MaxAgeSeconds, good = intField(m, "maxAgeSeconds")
		ok = ok && good
		if !ok {
			return nil, "a rule holds a value cf-infra cannot write"
		}
		out = append(out, r)
	}
	if !sameRules(CORSRules(out), rules, false) {
		return nil, "a rule cannot be written so that it reads back the same"
	}
	return out, ""
}

// LifecycleFromAPI turns rules read from the API into a manifest's rules,
// or says why they cannot be written so that plan agrees with them.
func LifecycleFromAPI(rules []any) ([]manifest.LifecycleRule, string) {
	if keys := unknownKeys(rules, lifecycleSchema); len(keys) > 0 {
		return nil, "they have fields cf-infra does not know: " + strings.Join(keys, ", ")
	}
	var out []manifest.LifecycleRule
	for _, x := range rules {
		m, _ := x.(map[string]any)
		id, ok := m["id"].(string)
		r := manifest.LifecycleRule{ID: id}
		if e, isBool := m["enabled"].(bool); isBool {
			r.Enabled = &e
		} else {
			ok = false
		}
		if c, isMap := m["conditions"].(map[string]any); isMap {
			r.Conditions = &manifest.LifecycleConditions{}
			if p, has := c["prefix"]; has {
				s, isString := p.(string)
				r.Conditions.Prefix, ok = &s, ok && isString
			}
		} else {
			ok = false
		}
		var good bool
		r.DeleteObjectsTransition, good = transitionFromAPI(m, "deleteObjectsTransition")
		ok = ok && good
		r.AbortMultipartUploadsTransition, good = transitionFromAPI(m, "abortMultipartUploadsTransition")
		ok = ok && good
		if v, has := m["storageClassTransitions"]; has {
			list, isList := v.([]any)
			ts := []manifest.StorageClassTransition{}
			ok = ok && isList
			for _, item := range list {
				tm, _ := item.(map[string]any)
				sc, isString := tm["storageClass"].(string)
				c, good := conditionFromAPI(tm["condition"])
				ok = ok && isString && good
				ts = append(ts, manifest.StorageClassTransition{Condition: c, StorageClass: sc})
			}
			r.StorageClassTransitions = &ts
		}
		if !ok || id == "" {
			return nil, "a rule holds a value cf-infra cannot write"
		}
		out = append(out, r)
	}
	if !sameRules(LifecycleRules(out), rules, true) {
		return nil, "a rule cannot be written so that it reads back the same"
	}
	return out, ""
}

func transitionFromAPI(m map[string]any, key string) (*manifest.LifecycleTransition, bool) {
	v, has := m[key]
	if !has {
		return nil, true
	}
	tm, isMap := v.(map[string]any)
	c, ok := conditionFromAPI(tm["condition"])
	return &manifest.LifecycleTransition{Condition: c}, isMap && ok
}

func conditionFromAPI(v any) (*manifest.LifecycleCondition, bool) {
	m, isMap := v.(map[string]any)
	if !isMap {
		return nil, false
	}
	t, ok := m["type"].(string)
	c := &manifest.LifecycleCondition{Type: t}
	var good bool
	c.MaxAge, good = intField(m, "maxAge")
	ok = ok && good
	if d, has := m["date"]; has {
		s, isString := d.(string)
		c.Date, ok = &s, ok && isString
	}
	return c, ok
}

func stringList(m map[string]any, key string) (*[]string, bool) {
	v, has := m[key]
	if !has {
		return nil, true
	}
	list, ok := v.([]any)
	out := []string{}
	for _, x := range list {
		s, isString := x.(string)
		ok = ok && isString
		out = append(out, s)
	}
	return &out, ok
}

func intField(m map[string]any, key string) (*int, bool) {
	v, has := m[key]
	if !has {
		return nil, true
	}
	f, ok := v.(float64)
	if !ok || f != math.Trunc(f) || math.Abs(f) > math.MaxInt32 {
		return nil, false
	}
	n := int(f)
	return &n, true
}

// show is how a rule reads in the plan: the API's value with snake_case
// keys, in flow style, keys in the order a manifest writes them.
func show(v any) string {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			oi, oj := keyOrder(keys[i]), keyOrder(keys[j])
			if oi != oj {
				return oi < oj
			}
			return keys[i] < keys[j]
		})
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = snake(k) + ": " + show(x[k])
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case []any:
		parts := make([]string, len(x))
		for i, item := range x {
			parts[i] = show(item)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case string:
		if x == "" || strings.ContainsAny(x, ",{}[]\"") || strings.Contains(x, ": ") || strings.HasSuffix(x, ":") || strings.TrimSpace(x) != x {
			return strconv.Quote(x)
		}
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case nil:
		return "null"
	}
	return fmt.Sprint(v)
}

var order = []string{
	"id", "enabled", "conditions", "prefix", "allowed", "origins", "methods", "headers", "exposeHeaders", "maxAgeSeconds",
	"deleteObjectsTransition", "abortMultipartUploadsTransition", "storageClassTransitions", "condition", "type", "maxAge", "date", "storageClass",
}

func keyOrder(k string) int {
	for i, o := range order {
		if o == k {
			return i
		}
	}
	return len(order)
}

// snake turns an API key into a manifest's ("exposeHeaders" into
// "expose_headers").
func snake(k string) string {
	var b strings.Builder
	for i, r := range k {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(r))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
