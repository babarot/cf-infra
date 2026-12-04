package manifest

import (
	"strings"
	"testing"
)

func TestCheckSetting(t *testing.T) {
	for _, tc := range []struct{ id, value, want string }{
		{"always_use_https", "on", ""},
		{"min_tls_version", "1.2", ""},
		{"tls_1_3", "on", "writing it also changes 0rtt"},
		{"0rtt", "off", "writing it also changes tls_1_3"},
		{"always_use_https", "true", `always_use_https is "true", want one of on, off`},
		{"min_tls_version", "1.20", "want one of 1.0, 1.1, 1.2, 1.3"},
		{"ssl", "origin_pull", "only Enterprise zones can use origin_pull"},
		{"security_level", "off", "only Enterprise zones can turn the security level off"},
		{"rocket_loader", "on", "zone setting rocket_loader is not one cf-infra manages"},
	} {
		got := CheckSetting(tc.id, tc.value)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s=%s: got %q, want %q", tc.id, tc.value, got, tc.want)
		}
	}
}

func TestSettingsAsWritten(t *testing.T) {
	set, err := Load([]string{write(t, head+"spec:\n  settings: { always_use_https: on, ipv6: off, min_tls_version: 1.0, http3: off }\n")})
	if err != nil {
		t.Fatal(err)
	}
	if errs, _ := Validate(set); len(errs) > 0 {
		t.Fatal(errs)
	}
	got := set.Zones[0].Spec.Settings
	if got["always_use_https"] != "on" || got["ipv6"] != "off" || got["min_tls_version"] != "1.0" {
		t.Errorf("values are not read as written: %q", got)
	}
}

func TestSettingsErrors(t *testing.T) {
	for body, want := range map[string]string{
		"spec:\n  settings: { rocket_loader: on }\n":   "rocket_loader is not one cf-infra manages",
		"spec:\n  settings: { ssl: origin_pull }\n":    "Free zones only",
		"spec:\n  settings: { always_use_https: 1 }\n": `always_use_https is "1"`,
	} {
		set, err := Load([]string{write(t, head+body)})
		if err != nil {
			t.Fatal(err)
		}
		if errs, _ := Validate(set); len(errs) == 0 || !strings.Contains(errs.Error(), want) {
			t.Errorf("%swant %q, got %v", body, want, errs)
		}
	}
	if _, err := Load([]string{write(t, head+"spec:\n  settings: { ssl: { value: full } }\n")}); err == nil {
		t.Errorf("a setting that is not a scalar loads")
	}
}
