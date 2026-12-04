package manifest

import (
	"strings"
	"testing"
)

func TestAccessValidate(t *testing.T) {
	pol := "apiVersion: cf-infra/v1alpha1\nkind: AccessPolicy\nmetadata: { name: p }\nspec:\n"
	app := "apiVersion: cf-infra/v1alpha1\nkind: AccessApplication\nmetadata: { name: a }\nspec:\n"
	for body, want := range map[string]string{
		pol + "  decision: permit\n":                                    "decision is \"permit\"",
		pol + "  include: []\n":                                         "include is empty",
		pol + "  include: [{ email: a@example.com, everyone: true }]\n": "exactly one of",
		pol + "  include: [{ email: example.com }]\n":                   "is not an address",
		pol + "  include: [{ everyone: false }]\n":                      "everyone is written as true",
		pol + "  session_duration: 1 day\n":                             "not a duration",
		app + "  domain: Grafana.example.com\n":                         "not a lowercase hostname",
		app + "  policies: [x, x]\n":                                    "names x twice",
		pol + "  decision: allow\n---\n" + pol + "  decision: allow\n":  "is also written at",
	} {
		set, err := Load([]string{write(t, body)})
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if errs, _ := Validate(set); len(errs) == 0 || !strings.Contains(errs.Error(), want) {
			t.Errorf("%swant %q, got %v", body, want, errs)
		}
	}
	if _, err := Load([]string{write(t, pol+"  include: [{ group: admins }]\n")}); err == nil {
		t.Errorf("an unknown rule type loads")
	}
}

func TestTunnelValidate(t *testing.T) {
	tun := "apiVersion: cf-infra/v1alpha1\nkind: Tunnel\nmetadata: { name: home }\nspec:\n"
	for body, want := range map[string]string{
		tun + "  ingress: []\n": "ingress is empty",
		tun + "  ingress: [{ hostname: a.example.com, service: http://localhost:1 }]\n":                                "the last ingress rule must match everything",
		tun + "  ingress: [{ service: http_status:404 }, { service: http_status:404 }]\n":                              "matches everything, so the rules after it",
		tun + "  ingress: [{ hostname: A.example.com, service: http://x }, { service: http_status:404 }]\n":            "not a lowercase hostname",
		tun + "  ingress: [{ hostname: a.example.com }, { service: http_status:404 }]\n":                               "has no service",
		tun + "  ingress: [{ service: http_status:404 }]\n---\n" + tun + "  ingress: [{ service: http_status:404 }]\n": "is also written at",
	} {
		set, err := Load([]string{write(t, body)})
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if errs, _ := Validate(set); len(errs) == 0 || !strings.Contains(errs.Error(), want) {
			t.Errorf("%swant %q, got %v", body, want, errs)
		}
	}
}
