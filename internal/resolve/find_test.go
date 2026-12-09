package resolve

import (
	"strings"
	"testing"
)

// TestFindServiceToken checks that a name picks exactly one token, and that
// no match or several matches is an error that says so.
func TestFindServiceToken(t *testing.T) {
	tokens := []ServiceToken{{ID: "1", Name: "ci"}, {ID: "2", Name: "dup"}, {ID: "3", Name: "dup"}}
	got, err := FindServiceToken(tokens, "ci")
	if err != nil || got.ID != "1" {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, tc := range []struct{ name, want string }{
		{"none", "service token none does not exist, or the token cannot see it"},
		{"dup", "2 service tokens are named dup"},
	} {
		if _, err := FindServiceToken(tokens, tc.name); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}

// TestFindAccount checks the account pick: the only account when no name is
// written, an error when the choice is not unique, and one for a name that
// is missing or taken twice.
func TestFindAccount(t *testing.T) {
	one := []Account{{ID: "1", Name: "a"}}
	two := []Account{{ID: "1", Name: "a"}, {ID: "2", Name: "a"}, {ID: "3", Name: "b"}}
	if got, err := FindAccount(one, ""); err != nil || got.ID != "1" {
		t.Errorf("got %+v, %v", got, err)
	}
	for _, tc := range []struct {
		list       []Account
		name, want string
	}{
		{two, "", "the token can see 3 accounts; write metadata.account"},
		{two, "a", "2 accounts are named a"},
		{two, "x", "account x does not exist"},
	} {
		if _, err := FindAccount(tc.list, tc.name); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: got %v, want %q", tc.name, err, tc.want)
		}
	}
}

// TestFindZoneErrors checks the messages for a zone that is not seen, in an
// account or not, and for one that exists in several accounts.
func TestFindZoneErrors(t *testing.T) {
	zones := []Zone{{ID: "1", Name: "example.com", AccountName: "a"}, {ID: "2", Name: "example.com", AccountName: "b"}}
	for _, tc := range []struct{ name, account, want string }{
		{"example.com", "", "zone example.com exists in 2 accounts; write metadata.account"},
		{"example.org", "", "zone example.org does not exist, or the token cannot see it"},
		{"example.com", "c", "zone example.com does not exist in account c, or the token cannot see it"},
	} {
		if _, err := FindZone(zones, tc.name, tc.account); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s/%s: got %v, want %q", tc.name, tc.account, err, tc.want)
		}
	}
	if z, err := FindZone(zones, "EXAMPLE.com.", "b"); err != nil || z.ID != "2" {
		t.Errorf("got %+v, %v", z, err)
	}
}

// TestFindTunnelErrors checks the messages for a Tunnel that is missing or
// named twice.
func TestFindTunnelErrors(t *testing.T) {
	tunnels := []Tunnel{{ID: "1", Name: "x"}, {ID: "2", Name: "x"}}
	for _, tc := range []struct{ name, want string }{
		{"x", "2 tunnels are named x"},
		{"y", "tunnel y does not exist, or the token cannot see it"},
	} {
		if _, err := FindTunnel(tunnels, tc.name); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}
