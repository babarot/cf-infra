//go:build live

package infra

// The live build tag runs the same tests against a real test zone:
//
//	CFINFRA_LIVE_ZONE=cf-infra-test.example CFINFRA_LIVE_TOKEN_FILE=/path/to/token \
//	  go test -tags live ./internal/infra
//
// The token needs DNS write and Zone Settings write on that zone only.
// Every record of the zone is deleted before each test, and the settings
// cf-infra manages are put back after it, so the zone's name must start
// with "cf-infra-".
// Tests that need what the API cannot make (read-only records, Tunnels,
// injected failures) are skipped.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/resolve"
)

func init() {
	newBackend = newLiveBackend
}

type liveBackend struct {
	c     *cf.Client
	token string
	name  string
	id    string
}

func newLiveBackend(t *testing.T) backend {
	t.Helper()
	name, tokenFile := os.Getenv("CFINFRA_LIVE_ZONE"), os.Getenv("CFINFRA_LIVE_TOKEN_FILE")
	if name == "" || tokenFile == "" {
		t.Skip("CFINFRA_LIVE_ZONE and CFINFRA_LIVE_TOKEN_FILE are not set")
	}
	if !strings.HasPrefix(name, "cf-infra-") {
		t.Fatalf("the live zone's name must start with cf-infra-: every record of it is deleted")
	}
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	c := cf.New(cf.Options{Token: strings.TrimSpace(string(token)), MaxRetries: -1})
	zones, err := resolve.Zones(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	z, err := resolve.FindZone(zones, name, "")
	if err != nil {
		t.Fatal(err)
	}
	b := &liveBackend{c: c, token: strings.TrimSpace(string(token)), name: z.Name, id: z.ID}
	b.reset(t)
	saved := map[string]string{}
	for _, id := range manifest.SettingIDs() {
		saved[id] = b.setting(t, id)
	}
	t.Cleanup(func() {
		b.reset(t)
		for id, v := range saved {
			if b.setting(t, id) != v {
				b.setSetting(t, id, v)
			}
		}
	})
	return b
}

func (b *liveBackend) client() *cf.Client {
	// A fresh client per engine, so that request counts start at zero.
	return cf.New(cf.Options{Token: b.token, MaxRetries: -1})
}

func (b *liveBackend) zoneName() string { return b.name }

func (b *liveBackend) reset(t *testing.T) {
	t.Helper()
	for _, r := range b.records(t) {
		if r.Meta.ReadOnly {
			continue
		}
		if _, err := b.c.Write(context.Background(), http.MethodDelete, "zones/"+b.id+"/dns_records/"+r.ID, nil, cf.Idempotent); err != nil {
			t.Fatalf("reset: %v", err)
		}
	}
}

func (b *liveBackend) addRecord(t *testing.T, r cffake.Record) {
	t.Helper()
	body := map[string]any{"type": r.Type, "name": r.Name, "content": r.Content, "proxied": r.Proxied}
	if r.TTL != 0 {
		body["ttl"] = r.TTL
	}
	if r.Comment != nil {
		body["comment"] = *r.Comment
	}
	if r.Priority != nil {
		body["priority"] = *r.Priority
	}
	if _, err := b.c.Write(context.Background(), http.MethodPost, "zones/"+b.id+"/dns_records", body, cf.NonIdempotent); err != nil {
		t.Fatalf("add %s %s: %v", r.Type, r.Name, err)
	}
}

func (b *liveBackend) records(t *testing.T) []cffake.Record {
	t.Helper()
	items, err := b.c.List(context.Background(), "zones/"+b.id+"/dns_records", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]cffake.Record, 0, len(items))
	for _, raw := range items {
		var r cffake.Record
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func (b *liveBackend) setting(t *testing.T, id string) string {
	t.Helper()
	raw, err := b.c.Get(context.Background(), "zones/"+b.id+"/settings/"+id)
	if err != nil {
		t.Fatalf("read setting %s: %v", id, err)
	}
	var s struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s.Value
}

func (b *liveBackend) setSetting(t *testing.T, id, value string) {
	t.Helper()
	if _, err := b.c.Write(context.Background(), http.MethodPatch, "zones/"+b.id+"/settings/"+id, map[string]string{"value": value}, cf.Idempotent); err != nil {
		t.Fatalf("set setting %s: %v", id, err)
	}
}
