package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestValidateWorkers checks the Worker rules validation enforces.
func TestValidateWorkers(t *testing.T) {
	for _, tc := range []struct{ doc, want string }{
		{"metadata: { name: a }\nspec:\n  routes:\n    - pattern: /*\n", "has no hostname"},
		{"metadata: { name: a }\nspec:\n  routes:\n    - pattern: https://example.com/*\n", "has a scheme"},
		{"metadata: { name: a }\nspec:\n  routes:\n    - pattern: App.example.com/*\n", "upper case"},
		{"metadata: { name: a }\nspec:\n  routes:\n    - pattern: a.*.example.com/*\n", "wildcard inside"},
		{"metadata: { name: a }\nspec:\n  custom_domains:\n    - hostname: \"*.example.com\"\n", "is not a hostname"},
		{"metadata: { name: a }\nreconcile: { custom_domains: authoritative }\nspec: {}\n", "spec.custom_domains is not written"},
		{"metadata: { name: a }\nreconcile: { routes: all }\nspec: {}\n", `reconcile.routes is "all"`},
		{"metadata: { name: a }\nspec:\n  routes:\n    - pattern: x.example.com/*\n---\napiVersion: cf-infra/v1alpha1\nkind: Worker\nmetadata: { name: b }\nspec:\n  routes:\n    - pattern: x.example.com/*\n", "a route belongs to one Worker"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "w.yaml"), []byte("apiVersion: cf-infra/v1alpha1\nkind: Worker\n"+tc.doc), 0o644); err != nil {
			t.Fatal(err)
		}
		set, err := Load([]string{dir})
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		errs, _ := Validate(set)
		if !strings.Contains(errs.Error(), tc.want) {
			t.Errorf("%q: errors %q, want %q", tc.doc, errs.Error(), tc.want)
		}
	}
}

// TestCheckPatternWithoutPath checks that a route may leave out its path,
// as the API allows.
func TestCheckPatternWithoutPath(t *testing.T) {
	for _, p := range []string{"example.com", "*.example.com", "app.example.com"} {
		if msg := CheckPattern(p); msg != "" {
			t.Errorf("CheckPattern(%q) = %q, want no error", p, msg)
		}
	}
}
