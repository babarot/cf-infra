package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestR2Validate(t *testing.T) {
	bucket := func(meta, spec string) string {
		return "apiVersion: cf-infra/v1alpha1\nkind: R2Bucket\nmetadata: { name: images" + meta + " }\nspec:\n" + spec
	}
	rule := func(body string) string { return bucket("", "  lifecycle:\n    - "+body+"\n") }
	for _, tc := range []struct{ body, want string }{
		{bucket(", jurisdiction: fedramp", "  {}\n"), "jurisdiction fedramp is not supported"},
		{bucket(", jurisdiction: us", "  {}\n"), `jurisdiction is "us"`},
		{bucket(", jurisdiction: eu", "  location_hint: weur\n"), "location_hint is written for a bucket in jurisdiction eu"},
		{bucket("", "  location_hint: WEUR\n"), `location_hint is "WEUR"`},
		{bucket("", "  managed_domain: {}\n"), "managed_domain has no enabled"},
		{bucket("", "  cors: [{ allowed: { methods: [GET] } }]\n"), "allowed.origins is missing"},
		{bucket("", "  cors: [{ allowed: { origins: ['*'], methods: [get] } }]\n"), `method "get"`},
		{rule("{ enabled: true, conditions: {} }"), "has no id"},
		{rule("{ id: a, conditions: {} }"), "enabled is missing"},
		{rule("{ id: a, enabled: true }"), "conditions is missing"},
		{rule("{ id: a, enabled: true, conditions: {} }\n    - { id: a, enabled: true, conditions: {} }"), "written twice"},
		{rule("{ id: a, enabled: true, conditions: {}, delete_objects_transition: { condition: { type: Age } } }"), "positive max_age"},
		{rule("{ id: a, enabled: true, conditions: {}, delete_objects_transition: { condition: { type: Date, date: 2030-01-01 } } }"), "not an RFC 3339 time"},
		{rule("{ id: a, enabled: true, conditions: {}, abort_multipart_uploads_transition: { condition: { type: Date, date: '2030-01-01T00:00:00Z' } } }"), "want Age"},
		{rule("{ id: a, enabled: true, conditions: {}, storage_class_transitions: [{ condition: { type: Age, max_age: 1 } }] }"), "has no storage_class"},
		{bucket("", "  {}\n---\n") + bucket(", jurisdiction: default", "  {}\n"), "is also written at"},
		{"apiVersion: cf-infra/v1alpha1\nkind: R2Bucket\nmetadata: { name: Images }\nspec: {}\n", "is not 3 to 63 lowercase"},
	} {
		set, err := Load([]string{write(t, tc.body)})
		if err != nil {
			t.Fatalf("%s: %v", tc.body, err)
		}
		if errs, _ := Validate(set); len(errs) == 0 || !strings.Contains(errs.Error(), tc.want) {
			t.Errorf("%swant %q, got %v", tc.body, tc.want, errs)
		}
	}
	// One name in two jurisdictions is two buckets.
	ok := bucket("", "  {}\n---\n") + bucket(", jurisdiction: eu", "  lifecycle:\n    - id: x\n      enabled: true\n      conditions: { prefix: tmp/ }\n      delete_objects_transition: { condition: { type: Date, date: 2030-01-01T00:00:00Z } }\n")
	set, err := Load([]string{write(t, ok)})
	if err != nil {
		t.Fatal(err)
	}
	if errs, _ := Validate(set); len(errs) > 0 {
		t.Errorf("want no errors, got %v", errs)
	}
	if d := (*set.Buckets[1].Spec.Lifecycle)[0].DeleteObjectsTransition.Condition.Date; d == nil || *d != "2030-01-01T00:00:00Z" {
		t.Errorf("an unquoted date reads as %v", d)
	}
	if _, err := Load([]string{write(t, bucket("", "  cors: [{ allowed: { origins: ['*'], methods: [GET] }, exposeHeaders: [etag] }]\n"))}); err == nil {
		t.Errorf("an unknown key loads")
	}
}

// TestValidateR2CustomDomains checks the rules on a bucket's custom
// domains, including that a hostname has one owner across buckets and
// Workers.
func TestValidateR2CustomDomains(t *testing.T) {
	bucket := func(name, extra string) string {
		return "apiVersion: cf-infra/v1alpha1\nkind: R2Bucket\nmetadata: { name: " + name + " }\n" + extra
	}
	for _, tc := range []struct{ doc, want string }{
		{bucket("images", "spec:\n  custom_domains:\n    - domain: \"*.example.com\"\n"), "is not a hostname"},
		{bucket("images", "spec:\n  custom_domains:\n    - domain: img.example.com\n      min_tls: \"1.4\"\n"), `min_tls is "1.4"`},
		{bucket("images", "spec:\n  custom_domains:\n    - domain: img.example.com\n    - domain: img.example.com\n"), "is written twice"},
		{bucket("images", "reconcile: { custom_domains: authoritative }\nspec: {}\n"), "spec.custom_domains is not written"},
		{bucket("images", "reconcile: { custom_domains: all }\nspec: {}\n"), `reconcile.custom_domains is "all"`},
		{bucket("images", "spec:\n  custom_domains:\n    - domain: img.example.com\n") + "---\n" + bucket("other", "spec:\n  custom_domains:\n    - domain: img.example.com\n"), "a hostname is a custom domain of one bucket"},
		{bucket("images", "spec:\n  custom_domains:\n    - domain: img.example.com\n") + "---\napiVersion: cf-infra/v1alpha1\nkind: Worker\nmetadata: { name: app }\nspec:\n  custom_domains:\n    - hostname: img.example.com\n", "is also a Worker's custom domain"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "r2.yaml"), []byte(tc.doc), 0o644); err != nil {
			t.Fatal(err)
		}
		set, err := Load([]string{dir})
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		errs, _ := Validate(set)
		if !strings.Contains(errs.Error(), tc.want) {
			t.Errorf("errors %q, want %q", errs.Error(), tc.want)
		}
	}
}
