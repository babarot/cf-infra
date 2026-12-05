package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "m.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const head = "apiVersion: cf-infra/v1alpha1\nkind: Zone\nmetadata:\n  name: example.com\n"

func TestLoadRejectsUnknownKeysWithTheirLine(t *testing.T) {
	p := write(t, head+"spec:\n  records:\n    - { name: www, type: A, content: 192.0.2.1, proxiedd: true }\n")
	_, err := Load([]string{p})
	if err == nil || !strings.Contains(err.Error(), "line 7") || !strings.Contains(err.Error(), "proxiedd") {
		t.Fatalf("want the unknown key with its line, got %v", err)
	}
}

func TestLoadReadsSeveralDocumentsAndKeepsRecordLines(t *testing.T) {
	p := write(t, head+"spec:\n  records:\n    - { name: a, type: A, content: 192.0.2.1 }\n    - { name: b, type: A, content: 192.0.2.2 }\n---\n"+strings.Replace(head, "example.com", "example.net", 1))
	set, err := Load([]string{p})
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Zones) != 2 {
		t.Fatalf("want 2 zones, got %d", len(set.Zones))
	}
	if got := set.Zones[0].RecordSources[1].Line; got != 8 {
		t.Errorf("second record is on line 8, got %d", got)
	}
	if set.Zones[1].Source.Line != 10 {
		t.Errorf("second document starts on line 10, got %d", set.Zones[1].Source.Line)
	}
}

func TestLoadTellsUnwrittenFromWritten(t *testing.T) {
	p := write(t, head+"spec:\n  records:\n    - { name: a, type: A, content: 192.0.2.1, proxied: false }\n    - { name: b, type: A, content: 192.0.2.2 }\n")
	set, err := Load([]string{p})
	if err != nil {
		t.Fatal(err)
	}
	rs := set.Zones[0].Spec.RecordList()
	if rs[0].Proxied == nil || *rs[0].Proxied {
		t.Errorf("proxied: false is written")
	}
	if rs[1].Proxied != nil {
		t.Errorf("proxied is not written")
	}
}

func TestLoadRejectsOtherKindsAndVersions(t *testing.T) {
	for body, want := range map[string]string{
		"apiVersion: cf-infra/v1alpha1\nkind: Bucket\n": `kind "Bucket" is not supported`,
		"apiVersion: v2\nkind: Zone\n":                  `apiVersion is "v2"`,
	} {
		_, err := Load([]string{write(t, body)})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

func TestValidate(t *testing.T) {
	cases := map[string]string{
		"    - { name: p, type: A, content: 192.0.2.1, proxied: true, ttl: 300 }\n":                                "proxied with ttl 300",
		"    - { name: c, type: CNAME, content: x.example.net }\n    - { name: c, type: A, content: 192.0.2.1 }\n": "has a CNAME and an A record",
		"    - { name: d, type: A, content: 192.0.2.1 }\n    - { name: D., type: A, content: 192.0.2.1 }\n":        "written twice",
		"    - { name: a, type: A, content: 2001:db8::1 }\n":                                                       "is not an IPv4 address",
		"    - { name: m, type: MX, content: mx.example.net }\n":                                                   "MX m has no priority",
		"    - { name: s, type: SRV, content: x }\n":                                                               "not supported yet",
		"    - { name: t, type: A, tunnel: home }\n":                                                               "only a CNAME can",
		"    - { name: x, type: a, content: 192.0.2.1 }\n":                                                         "upper case",
		"    - { name: c, type: CNAME, content: \"pending-tunnel:home\" }\n":                                       "is not a hostname",
	}
	for recs, want := range cases {
		set, err := Load([]string{write(t, head+"spec:\n  records:\n"+recs)})
		if err != nil {
			t.Fatal(err)
		}
		errs, _ := Validate(set)
		if len(errs) == 0 || !strings.Contains(errs.Error(), want) {
			t.Errorf("records\n%swant %q, got %v", recs, want, errs)
		}
	}
}

func TestValidateWarnsAboutWhatRFCForbids(t *testing.T) {
	set, err := Load([]string{write(t, head+"spec:\n  records:\n    - { name: c, type: CNAME, content: x.example.net }\n    - { name: c, type: TXT, content: hi }\n")})
	if err != nil {
		t.Fatal(err)
	}
	errs, warns := Validate(set)
	if len(errs) > 0 || len(warns) != 1 || !strings.Contains(warns[0].Message, "RFC 1034") {
		t.Fatalf("want one warning, got %v %v", errs, warns)
	}
}

func TestValidateRejectsAZoneWrittenTwice(t *testing.T) {
	set, err := Load([]string{write(t, head+"---\n"+head)})
	if err != nil {
		t.Fatal(err)
	}
	if errs, _ := Validate(set); len(errs) != 1 || !strings.Contains(errs.Error(), "a zone is written by one Zone") {
		t.Fatalf("got %v", errs)
	}
}

func TestNormalize(t *testing.T) {
	for _, c := range []struct{ name, want string }{
		{"@", "example.com"}, {"WWW", "www.example.com"}, {"www.example.com.", "www.example.com"}, {"Example.COM", "example.com"},
	} {
		if got, _ := FQDN("example.com", c.name); got != c.want {
			t.Errorf("FQDN(%q) = %q, want %q", c.name, got, c.want)
		}
	}
	for _, c := range []struct{ t, in, want string }{
		{"AAAA", "2001:0DB8:0:0:0:0:0:1", "2001:db8::1"},
		{"CNAME", "Origin.Example.NET.", "origin.example.net"},
		{"TXT", "Keep As Is.", "Keep As Is."},
	} {
		if got, _ := Content(c.t, c.in); got != c.want {
			t.Errorf("Content(%s, %q) = %q, want %q", c.t, c.in, got, c.want)
		}
	}
	if RelativeName("example.com", "a.b.example.com") != "a.b" || RelativeName("example.com", "example.com") != "@" {
		t.Errorf("RelativeName")
	}
}

func TestIgnoreRuleMatches(t *testing.T) {
	r := IgnoreRule{Name: "_acme-challenge*", Type: "TXT"}
	if !r.Matches("example.com", "TXT", "_acme-challenge.example.com") || r.Matches("example.com", "A", "_acme-challenge.example.com") {
		t.Errorf("ignore rule")
	}
}

func TestValidateReviewCases(t *testing.T) {
	cases := map[string]string{
		"reconcile:\n  records: authoritative\n":                                                                                                  "spec.records is not written",
		"reconcile:\n  records: authoritative\nspec:\n  records:\n":                                                                               "spec.records is not written",
		"ignore:\n  records:\n    - { name: \"[abc\" }\nspec:\n  records: []\n":                                                                   "not a valid pattern",
		"ignore:\n  records:\n    - { name: \"_acme*\", type: TXT }\nspec:\n  records:\n    - { name: _acme-challenge, type: TXT, content: x }\n": "a record cannot be both",
	}
	for body, want := range cases {
		set, err := Load([]string{write(t, head+body)})
		if err != nil {
			t.Fatal(err)
		}
		errs, _ := Validate(set)
		if len(errs) == 0 || !strings.Contains(errs.Error(), want) {
			t.Errorf("%swant %q, got %v", body, want, errs)
		}
	}
	set, err := Load([]string{write(t, head+"reconcile:\n  records: authoritative\nspec:\n  records: []\n")})
	if err != nil {
		t.Fatal(err)
	}
	if errs, _ := Validate(set); len(errs) > 0 || !set.Zones[0].HasRecords {
		t.Errorf("records: [] is written: %v", errs)
	}
}

func TestRecordsWrittenThroughAnAlias(t *testing.T) {
	// Anchors do not cross documents; an empty ignore list is the one
	// sequence before spec a Zone can anchor.
	set, err := Load([]string{write(t, head+"reconcile:\n  records: authoritative\nignore: { records: &none [] }\nspec:\n  records: *none\n")})
	if err != nil {
		t.Fatal(err)
	}
	if !set.Zones[0].HasRecords {
		t.Errorf("records written through an alias are written")
	}
	if errs, _ := Validate(set); len(errs) > 0 {
		t.Errorf("got %v", errs)
	}
}

func TestRecordsPresence(t *testing.T) {
	cases := map[string]bool{
		"spec:\n  records:\n":    false,
		"spec:\n  records: ~\n":  false,
		"spec: {}\n":             false,
		"spec:\n  records: []\n": true,
		"spec:\n  <<:\n    records:\n      - { name: www, type: A, content: 192.0.2.1 }\n": true,
	}
	for body, want := range cases {
		set, err := Load([]string{write(t, head+body)})
		if err != nil {
			t.Fatalf("%s%v", body, err)
		}
		if got := set.Zones[0].HasRecords; got != want {
			t.Errorf("%swant HasRecords %v, got %v", body, want, got)
		}
	}
}

func TestTrailingSeparator(t *testing.T) {
	set, err := Load([]string{write(t, head+"spec:\n  records: []\n---\n")})
	if err != nil || len(set.Zones) != 1 {
		t.Fatalf("a file ending in --- does not load: %v", err)
	}
}

// TestAuthoritativeTypesAreFixed pins the types authoritative deletes:
// adding one would make a new binary delete records the same manifest
// left alone.
func TestAuthoritativeTypesAreFixed(t *testing.T) {
	var got []string
	for _, ty := range []string{"A", "AAAA", "CAA", "CNAME", "HTTPS", "MX", "NS", "PTR", "SRV", "SVCB", "TXT"} {
		if DeletedByAuthoritative(ty) {
			got = append(got, ty)
		}
	}
	if strings.Join(got, ",") != "A,AAAA,CNAME,MX,NS,TXT" {
		t.Errorf("authoritative deletes %v", got)
	}
}
