package infra

import (
	"context"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/write"
)

// TestTunnelGoneAfterPlan checks that a Tunnel deleted between plan and
// apply is not written: the configuration cannot be read again.
func TestTunnelGoneAfterPlan(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	tun := fake.AddTunnel(account, "home")
	w.accessManifest(tunnelDoc("home", "    - { hostname: a.example.com, service: http://localhost:1 }\n    - { service: http_status:404 }\n"))
	res := w.plan()
	fake.DeleteTunnel(account, tun.ID)
	results, err := w.engine().Apply(context.Background(), res)
	if err == nil || stoppedWith(results[0]) != write.Failed {
		t.Fatalf("want failed: %v\n%s", err, w.out.String())
	}
	w.mustContain("it could not be read again before sending")
	if writes := strings.Join(fake.Writes(), ","); strings.Contains(writes, "configurations") {
		t.Errorf("the configuration was sent: %s", writes)
	}
}

// TestTunnelConfigMismatch checks that a configuration response that does
// not hold what was sent is reported as Mismatched, naming the key.
func TestTunnelConfigMismatch(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddTunnel(account, "home")
	w.accessManifest(tunnelDoc("home", "    - { hostname: a.example.com, path: /x, service: http://localhost:1 }\n    - { service: http_status:404 }\n"))
	res := w.plan()
	w.mustContain("a.example.com/x")
	fake.ResponseHook = func(method, path string, result any) {
		m, _ := result.(map[string]any)
		if cfg, ok := m["config"].(map[string]any); ok && method == "PUT" {
			cfg["ingress"] = []any{rule("", "http_status:404")}
		}
	}
	results, err := w.engine().Apply(context.Background(), res)
	if err == nil || stoppedWith(results[0]) != write.Mismatched {
		t.Fatalf("want a mismatch: %v\n%s", err, w.out.String())
	}
	w.mustContain(`ingress came back as [{"service":"http_status:404"}]`)
}

// TestTunnelCreateMismatch checks that a creation response with another
// name, another config source or no id is reported as Mismatched, and that
// the ingress is then not written.
func TestTunnelCreateMismatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(m map[string]any)
		want   string
	}{
		{"name", func(m map[string]any) { m["name"] = "other" }, `name came back as "other"`},
		{"config_src", func(m map[string]any) { m["config_src"] = "local" }, `config_src came back as "local"`},
		{"id", func(m map[string]any) { delete(m, "id") }, "the response has no id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			w.accessManifest(tunnelDoc("home", "    - { service: http_status:404 }\n"))
			res := w.plan()
			fake.ResponseHook = func(method, path string, result any) {
				if m, ok := result.(map[string]any); ok && method == "POST" && strings.HasSuffix(path, "/cfd_tunnel") {
					tc.change(m)
				}
			}
			results, err := w.engine().Apply(context.Background(), res)
			if err == nil || stoppedWith(results[0]) != write.Mismatched {
				t.Fatalf("want a mismatch: %v\n%s", err, w.out.String())
			}
			w.mustContain(tc.want)
			noSecrets(t, "the apply output", w.out.String())
			if writes := strings.Join(fake.Writes(), ","); strings.Contains(writes, "configurations") {
				t.Errorf("the configuration was sent: %s", writes)
			}
		})
	}
}
