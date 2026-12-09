package importer

import "testing"

// TestParseTarget checks the targets import accepts, and that anything else
// is refused with the list of what is written.
func TestParseTarget(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Target
	}{
		{"access", Target{Kind: "access"}},
		{"r2", Target{Kind: "r2"}},
		{"d1", Target{Kind: "d1"}},
		{"workers", Target{Kind: "workers"}},
		{"zone/example.com", Target{Kind: "zone", Name: "example.com"}},
		{"tunnel/home", Target{Kind: "tunnel", Name: "home"}},
	} {
		got, err := ParseTarget(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("%q: got %+v, %v", tc.in, got, err)
		}
	}
	for _, in := range []string{"", "zone", "zone/", "tunnel/", "r2/x", "worker", "Access", "x/y"} {
		if _, err := ParseTarget(in); err == nil {
			t.Errorf("%q: want an error", in)
		}
	}
}
