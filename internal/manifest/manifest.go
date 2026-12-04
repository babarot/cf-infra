// Package manifest holds the manifest types, reads and validates manifest
// files, and owns the rules shared by validation and planning: how names and
// contents are normalized and which record combinations Cloudflare rejects.
//
// The YAML library is used only in this package (ADR-007).
package manifest

// APIVersion is the only apiVersion cf-infra reads.
const APIVersion = "cf-infra/v1alpha1"

// Kinds.
const (
	KindZone = "Zone"
)

// Reconcile modes, in gh-infra's vocabulary (ADR-001).
const (
	Additive      = "additive"
	Authoritative = "authoritative"
)

// Zone is the DNS records of one zone.
type Zone struct {
	APIVersion string         `yaml:"apiVersion"`
	Kind       string         `yaml:"kind"`
	Metadata   ZoneMetadata   `yaml:"metadata"`
	Reconcile  *ZoneReconcile `yaml:"reconcile"`
	Ignore     *ZoneIgnore    `yaml:"ignore"`
	Spec       ZoneSpec       `yaml:"spec"`
}

// ZoneMetadata names the zone, and optionally its account.
type ZoneMetadata struct {
	Name string `yaml:"name"`
	// Account is the account's name. It is needed only when zones of the
	// same name exist in several accounts the token can see.
	Account string `yaml:"account"`
}

// ZoneReconcile says how each collection of a zone is compared.
type ZoneReconcile struct {
	// Records decides whether types and names the manifest does not write
	// are deleted (authoritative) or left alone (additive, the default).
	Records string `yaml:"records"`
}

// ZoneIgnore lists, per collection like reconcile, what is left out of
// comparison.
type ZoneIgnore struct {
	Records []IgnoreRule `yaml:"records"`
}

// IgnoredRecords are the zone's ignore rules for records.
func (z *Zone) IgnoredRecords() []IgnoreRule {
	if z.Ignore == nil {
		return nil
	}
	return z.Ignore.Records
}

// IgnoreRule excludes records other systems create from comparison. Name is
// relative to the zone and may contain shell patterns ("*"); an empty Type
// matches every type.
type IgnoreRule struct {
	Name string `yaml:"name"`
	Type string `yaml:"type"`
}

// ZoneSpec is what Cloudflare holds for the zone.
type ZoneSpec struct {
	// Records is nil when spec.records is missing or null, and points to
	// a list, perhaps empty, when it is written. Presence is read from the
	// decoded value, so that merge keys and aliases count as written.
	Records *[]Record `yaml:"records"`
	// Settings are zone settings by their API ID, with the value as the API
	// writes it ("on", "1.2"). Settings not written are left alone.
	Settings map[string]string `yaml:"settings"`
}

// RecordList returns the written records, or none.
func (s ZoneSpec) RecordList() []Record {
	if s.Records == nil {
		return nil
	}
	return *s.Records
}

// Record is one DNS record. Pointer fields are nil when not written: a
// field that is not written is neither compared nor sent (ADR-001).
type Record struct {
	Name    string  `yaml:"name"`
	Type    string  `yaml:"type"`
	Content *string `yaml:"content"`
	// Tunnel names a Tunnel; plan resolves it to <uuid>.cfargotunnel.com.
	Tunnel   *string `yaml:"tunnel"`
	TTL      *int    `yaml:"ttl"`
	Proxied  *bool   `yaml:"proxied"`
	Comment  *string `yaml:"comment"`
	Priority *int    `yaml:"priority"`
}

// RecordsMode returns the zone's reconcile mode for records.
func (z *Zone) RecordsMode() string {
	if z.Reconcile == nil || z.Reconcile.Records == "" {
		return Additive
	}
	return z.Reconcile.Records
}
