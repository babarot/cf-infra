package r2

import (
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/manifest"
)

// TestBuildBucketErrors checks the plan errors for what the API's answer
// contradicts: a bucket in another jurisdiction than the one read, and a
// custom domain that plan did not look up.
func TestBuildBucketErrors(t *testing.T) {
	p := Build(Input{Name: "images", Jurisdiction: Default, Bucket: &Bucket{Name: "images", Jurisdiction: "eu"}})
	if got := strings.Join(p.Errors, "\n"); !strings.Contains(got, "bucket images was read in jurisdiction default, but the API says it is in eu") {
		t.Errorf("errors: %q", got)
	}
	if p.HasChanges() {
		t.Errorf("a plan with errors has changes")
	}
	if c, u, d := p.Counts(); c != 0 || u != 0 || d != 0 {
		t.Errorf("counts: %d %d %d", c, u, d)
	}

	list := []manifest.R2CustomDomain{{Domain: "img.example.com"}}
	p = Build(Input{Name: "images", Jurisdiction: Default, Bucket: &Bucket{Name: "images"}, Spec: manifest.R2BucketSpec{CustomDomains: &list}})
	if got := strings.Join(p.Errors, "\n"); !strings.Contains(got, "custom domain img.example.com was not looked up") {
		t.Errorf("errors: %q", got)
	}
}

// TestBuildAttachDefaultsToEnabled checks that a custom domain that does
// not write enabled is attached enabled.
func TestBuildAttachDefaultsToEnabled(t *testing.T) {
	list := []manifest.R2CustomDomain{{Domain: "img.example.com"}}
	p := Build(Input{Name: "images", Jurisdiction: Default, Bucket: &Bucket{Name: "images"},
		Spec:       manifest.R2BucketSpec{CustomDomains: &list},
		DomainInfo: map[string]DomainInfo{"img.example.com": {Zone: Zone{ID: "z1", Name: "example.com"}}}})
	if len(p.Errors) != 0 || len(p.Domains) != 1 || p.Domains[0].Enabled == nil || !*p.Domains[0].Enabled {
		t.Fatalf("plan: %+v", p)
	}
	if c, u, d := p.Counts(); c != 0 || u != 1 || d != 0 {
		t.Errorf("counts: %d %d %d", c, u, d)
	}
}
