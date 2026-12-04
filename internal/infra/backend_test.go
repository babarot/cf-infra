package infra

import (
	"testing"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/cffake"
)

// backend is where a test's zone lives: the fake API, or a real test zone
// (live_test.go, with the live build tag). The same test bodies run on both,
// so that the fake and the real API do not drift apart.
type backend interface {
	client() *cf.Client
	zoneName() string
	addRecord(t *testing.T, r cffake.Record)
	records(t *testing.T) []cffake.Record
	setting(t *testing.T, id string) string
	setSetting(t *testing.T, id, value string)
}

// newBackend makes the backend of a test. live_test.go replaces it.
var newBackend = func(t *testing.T) backend {
	f := cffake.New(t)
	return &fakeBackend{fake: f, zone: f.AddZone(zoneName, "acme")}
}

type fakeBackend struct {
	fake *cffake.Fake
	zone *cffake.Zone
}

func (b *fakeBackend) client() *cf.Client {
	return cf.New(cf.Options{Token: "test", BaseURL: b.fake.URL(), MaxRetries: 0})
}

func (b *fakeBackend) zoneName() string { return b.zone.Name }

func (b *fakeBackend) addRecord(_ *testing.T, r cffake.Record) { b.fake.AddRecord(b.zone, r) }

func (b *fakeBackend) records(*testing.T) []cffake.Record { return b.fake.Records(b.zone) }

func (b *fakeBackend) setting(_ *testing.T, id string) string { return b.fake.Setting(b.zone, id) }

func (b *fakeBackend) setSetting(_ *testing.T, id, value string) {
	b.fake.SetSetting(b.zone, id, value, true)
}
