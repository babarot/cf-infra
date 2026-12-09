package d1

import (
	"strings"
	"testing"
)

// TestBuildJurisdictionDiffers checks that a database in another
// jurisdiction than the manifest writes is an error that names the one it
// is in, and that a database whose answer has no ID cannot have its read
// replication sent.
func TestBuildJurisdictionDiffers(t *testing.T) {
	disabled := map[string]any{"mode": ModeDisabled}
	p := Build(Input{Name: "app", Jurisdiction: "fedramp", Spec: spec("", ""),
		Database: &Database{UUID: "u", Name: "app", Jurisdiction: "eu", JurisdictionRead: true, ReadReplication: disabled}})
	if got := strings.Join(p.Errors, "\n"); !strings.Contains(got, "jurisdiction is fedramp, but database app is in eu, and a database's jurisdiction cannot change; set jurisdiction to eu") {
		t.Errorf("errors: %q", got)
	}
	if c, u, d := p.Counts(); c != 0 || u != 0 || d != 0 {
		t.Errorf("counts: %d %d %d", c, u, d)
	}

	p = Build(Input{Name: "app", Spec: spec("", ModeAuto),
		Database: &Database{Name: "app", JurisdictionRead: true, ReadReplication: disabled}})
	if got := strings.Join(p.Errors, "\n"); !strings.Contains(got, "database app has no ID in the API's answer, so its read replication cannot be sent") {
		t.Errorf("errors: %q", got)
	}
}
