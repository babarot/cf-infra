package infra

import (
	"context"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/write"
)

// TestSettingsProperties checks ADR-001's properties for zone settings:
// apply changes what the plan showed, the next plan is empty, and settings
// the manifest does not write are left alone.
func TestSettingsProperties(t *testing.T) {
	w := newWorld(t)
	w.b.setSetting(t, "always_use_https", "off")
	w.b.setSetting(t, "min_tls_version", "1.0")
	w.b.setSetting(t, "ssl", "full")
	w.b.setSetting(t, "ipv6", "on")
	w.manifest(header(`spec:
  settings:
    always_use_https: on
    min_tls_version: "1.2"
    ssl: full
`))
	res := w.plan()
	if len(res.Changed()) != 1 {
		t.Fatalf("want one changed target:\n%s", w.out.String())
	}
	for _, s := range []string{"~ settings", "~ always_use_https  off → on", "~ min_tls_version   1.0 → 1.2", "0 to create", "2 to update"} {
		if !strings.Contains(w.out.String(), s) {
			t.Errorf("plan does not show %q:\n%s", s, w.out.String())
		}
	}
	if strings.Contains(w.out.String(), "ssl") || strings.Contains(w.out.String(), "records") {
		t.Errorf("plan shows what does not change:\n%s", w.out.String())
	}
	results, err := w.engine().Apply(context.Background(), res)
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, w.out.String())
	}
	if len(results[0].Ops) != 2 || !strings.Contains(w.out.String(), "settings: 2 changes applied") {
		t.Errorf("want two writes reported:\n%s", w.out.String())
	}
	for id, want := range map[string]string{"always_use_https": "on", "min_tls_version": "1.2", "ssl": "full", "ipv6": "on"} {
		if got := w.b.setting(t, id); got != want {
			t.Errorf("%s is %s after apply, want %s", id, got, want)
		}
	}
	w.out.Reset()
	if again := w.plan(); len(again.Changed()) > 0 {
		t.Errorf("the plan after apply shows changes:\n%s", w.out.String())
	}
}

// TestSettingsWithoutRecords checks that settings alone do not read or
// touch records, and records alone do not read settings.
func TestSettingsWithoutRecords(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.addRecord(cffake.Record{Type: "A", Name: zoneName, Content: "192.0.2.1"})
	w.b.setSetting(t, "http3", "on")
	w.manifest(header("spec:\n  settings: { http3: off }\n"))
	res := w.plan()
	if _, err := w.engine().Apply(context.Background(), res); err != nil {
		t.Fatalf("apply: %v\n%s", err, w.out.String())
	}
	if got := strings.Join(fake.Writes(), ","); !strings.HasSuffix(got, "/settings/http3") || strings.Count(got, ",") != 0 {
		t.Errorf("want one setting write, got %s", got)
	}
	if len(w.state()) != 1 {
		t.Errorf("records changed: %v", w.state())
	}
}

// TestSettingsAndRecordsOrder checks that settings are sent before the DNS
// batch, and that a setting that fails stops the rest of the zone.
func TestSettingsAndRecordsOrder(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		apply  bool
		want   write.Result
		report string
	}{
		{"rejected", 400, false, write.Failed, "setting security_level: failed, records: not sent"},
		{"unknown", 502, true, write.Unknown, "setting security_level: unknown, records: not sent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			w.manifest(header(`spec:
  settings: { always_online: on, security_level: high, ssl: strict }
  records:
    - { name: "@", type: A, content: 192.0.2.1 }
`))
			res := w.plan()
			fake.SettingHook = func(id string) (int, int, bool) {
				if id == "security_level" {
					return tc.status, 1000, tc.apply
				}
				return 0, 0, false
			}
			results, err := w.engine().Apply(context.Background(), res)
			if err == nil || stoppedWith(results[0]) != tc.want {
				t.Fatalf("want %s, got %v\n%s", tc.want, err, w.out.String())
			}
			out := w.out.String()
			for _, s := range []string{"settings: 1 change applied", tc.report, "The 1 setting before it was applied."} {
				if !strings.Contains(out, s) {
					t.Errorf("apply does not report %q:\n%s", s, out)
				}
			}
			if got := strings.Join(fake.Writes(), ","); strings.Contains(got, "/settings/ssl") || strings.Contains(got, "batch") {
				t.Errorf("writes after the failure were sent: %s", got)
			}
			fake.SettingHook = nil
			w.out.Reset()
			again := w.plan()
			c, u, _ := again.Changed()[0].Counts()
			wantU := 2 // security_level and ssl
			if tc.apply {
				wantU = 1 // security_level was applied
			}
			if c != 1 || u != wantU {
				t.Errorf("the next plan should show what is left (1 record, %d settings), got %d, %d:\n%s", wantU, c, u, w.out.String())
			}
		})
	}
}

// TestSettingsPlanErrors checks what leaves a zone out of the plan before
// anything is sent.
func TestSettingsPlanErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*cffake.Fake, *cffake.Zone)
		want  string
	}{
		{"paid plan", func(_ *cffake.Fake, z *cffake.Zone) { z.Plan = "pro" }, `the zone is on the "pro" plan`},
		{"not editable", func(f *cffake.Fake, z *cffake.Zone) { f.SetSetting(z, "ssl", "full", false) }, "ssl is not editable"},
		{"missing", func(f *cffake.Fake, z *cffake.Zone) { delete(z.Settings, "ssl") }, "ssl is not in the zone's settings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			tc.setup(fake, w.fakeZone())
			w.manifest(header("spec:\n  settings: { ssl: strict }\n"))
			res := w.plan()
			if len(res.Failed()) != 1 || !strings.Contains(w.out.String(), tc.want) {
				t.Errorf("want the zone skipped with %q:\n%s", tc.want, w.out.String())
			}
			if len(fake.Writes()) != 0 {
				t.Errorf("plan wrote: %v", fake.Writes())
			}
		})
	}
}

// TestNoSettingsOnPaidPlan checks that a paid zone whose manifest writes no
// settings plans as before.
func TestNoSettingsOnPaidPlan(t *testing.T) {
	w := newWorld(t)
	w.fakeZone().Plan = "pro"
	w.manifest(header("spec:\n  records:\n    - { name: \"@\", type: A, content: 192.0.2.1 }\n"))
	if res := w.plan(); len(res.Failed()) != 0 || len(res.Changed()) != 1 {
		t.Errorf("a paid zone without settings should plan:\n%s", w.out.String())
	}
}

// fakeZone returns the fake's zone, and skips the test against the real API.
func (w *world) fakeZone() *cffake.Zone {
	w.fake()
	b, _ := w.b.(*fakeBackend)
	return b.zone
}
