package d1

import (
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/write"
)

func spec(hint, mode string) manifest.D1DatabaseSpec {
	var s manifest.D1DatabaseSpec
	if hint != "" {
		s.PrimaryLocationHint = &hint
	}
	if mode != "" {
		s.ReadReplication = &manifest.D1ReadReplication{Mode: mode}
	}
	return s
}

// TestBuildCreate checks the plan of a new database: disabled read
// replication is what a new database has and sends nothing; another mode
// is a write after the creation.
func TestBuildCreate(t *testing.T) {
	p := Build(Input{Name: "app", Spec: spec("weur", ModeDisabled)})
	if !p.Create || p.ReadReplication != "" || p.LocationHint != "weur" || p.Jurisdiction != "" || len(p.Lines) != 1 {
		t.Fatalf("plan: %+v", p)
	}
	p = Build(Input{Name: "app", Jurisdiction: "eu", Spec: spec("", ModeAuto)})
	if !p.Create || p.ReadReplication != ModeAuto || p.Jurisdiction != "eu" || len(p.Lines) != 2 {
		t.Fatalf("plan: %+v", p)
	}
	if c, u, d := p.Counts(); c != 1 || u != 0 || d != 0 {
		t.Errorf("counts: %d %d %d", c, u, d)
	}
}

func TestBuildExisting(t *testing.T) {
	db := func(j string, read bool, rr map[string]any) *Database {
		return &Database{UUID: "u", Name: "app", Jurisdiction: j, JurisdictionRead: read, ReadReplication: rr}
	}
	disabled := map[string]any{"mode": ModeDisabled}
	for _, tc := range []struct {
		name         string
		jurisdiction string
		spec         manifest.D1DatabaseSpec
		db           *Database
		want         string // an error, or "" for none
		change       bool
	}{
		{"nothing written", "", spec("weur", ""), db("eu", true, disabled), "", false},
		{"mode changes", "", spec("", ModeAuto), db("", true, disabled), "", true},
		{"mode is the same", "eu", spec("", ModeDisabled), db("eu", true, disabled), "", false},
		{"jurisdiction written, none read", "eu", spec("", ""), db("", true, disabled), "has none", false},
		{"jurisdiction cannot be read", "eu", spec("", ""), db("", false, disabled), "jurisdiction of database app cannot be read", false},
		{"mode cannot be read", "", spec("", ModeAuto), db("", true, nil), "read replication of database app cannot be read", false},
		{"unknown fields", "", spec("", ModeAuto), db("", true, map[string]any{"mode": "disabled", "regions": []any{}}), "fields cf-infra does not know (regions)", false},
		{"another name read", "", spec("", ""), &Database{UUID: "u", Name: "other", JurisdictionRead: true}, "the API returned database other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := Build(Input{Name: "app", Jurisdiction: tc.jurisdiction, Spec: tc.spec, Database: tc.db})
			got := strings.Join(p.Errors, "\n")
			if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
				t.Fatalf("errors: %q, want %q", got, tc.want)
			}
			if p.HasChanges() != tc.change {
				t.Errorf("changes: %+v", p)
			}
			if tc.change {
				if c, u, d := p.Counts(); c != 0 || u != 1 || d != 0 {
					t.Errorf("counts: %d %d %d", c, u, d)
				}
			}
		})
	}
}

// TestCheckCreated checks a create response against the plan: the hint
// comes back in upper case, and none reads null.
func TestCheckCreated(t *testing.T) {
	p := &Plan{Name: "app", LocationHint: "weur"}
	for _, tc := range []struct {
		body string
		want string // a mismatch, or "" for none
	}{
		{`{"uuid":"u","name":"app","primary_location_hint":"WEUR","created_in_region":"WEUR","jurisdiction":null,"read_replication":{"mode":"disabled"}}`, ""},
		{`{"uuid":"u","name":"app","primary_location_hint":"ENAM","jurisdiction":null,"read_replication":{"mode":"disabled"}}`, "primary_location_hint came back as ENAM, not WEUR"},
		{`{"uuid":"u","name":"app","primary_location_hint":"WEUR","jurisdiction":"eu","read_replication":{"mode":"disabled"}}`, "jurisdiction came back as eu"},
		{`{"uuid":"u","name":"app","primary_location_hint":"WEUR","read_replication":{"mode":"disabled"}}`, "no jurisdiction"},
		{`{"uuid":"u","name":"app","primary_location_hint":"WEUR","jurisdiction":null,"read_replication":{"mode":"auto"}}`, `read_replication came back as {"mode":"auto"}`},
		{`{"name":"app","primary_location_hint":"WEUR","jurisdiction":null,"read_replication":{"mode":"disabled"}}`, "no ID"},
	} {
		id, out := checkCreated([]byte(tc.body), p)
		got := strings.Join(out.Mismatches, "; ")
		switch {
		case tc.want == "" && (out.Result != write.Succeeded || id != "u"):
			t.Errorf("%s: %v %q", tc.body, out.Result, got)
		case tc.want != "" && (out.Result != write.Mismatched || !strings.Contains(got, tc.want)):
			t.Errorf("%s: %v %q, want %q", tc.body, out.Result, got, tc.want)
		}
	}
}
