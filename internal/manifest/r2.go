package manifest

// KindR2Bucket is an R2 bucket (ADR-011). A bucket is named by its
// jurisdiction and metadata.name: the same name can exist in several
// jurisdictions. cf-infra creates buckets and never deletes them. A
// bucket's custom domains are owned per domain, and an authoritative
// collection detaches the ones not written (ADR-011).
const KindR2Bucket = "R2Bucket"

// R2 jurisdictions a manifest can write. A bucket whose manifest does not
// write one is in the default jurisdiction.
const (
	JurisdictionDefault = "default"
	JurisdictionEU      = "eu"
)

// LocationHints are the location hints a bucket or a database can be
// created with.
var LocationHints = []string{"apac", "eeur", "enam", "weur", "wnam", "oc"}

// R2Bucket is an R2 bucket and the configuration cf-infra manages on it.
type R2Bucket struct {
	APIVersion string           `yaml:"apiVersion"`
	Kind       string           `yaml:"kind"`
	Metadata   R2BucketMetadata `yaml:"metadata"`
	Reconcile  *R2Reconcile     `yaml:"reconcile"`
	Spec       R2BucketSpec     `yaml:"spec"`
}

// R2Reconcile says what plan does with the custom domains a manifest does
// not write: additive (the default) leaves them, authoritative deletes
// them, as a zone's records can be (ADR-003, ADR-011).
type R2Reconcile struct {
	CustomDomains string `yaml:"custom_domains"`
}

// CustomDomainsMode returns how the bucket's custom domains are reconciled.
func (b *R2Bucket) CustomDomainsMode() string {
	if b.Reconcile == nil || b.Reconcile.CustomDomains == "" {
		return Additive
	}
	return b.Reconcile.CustomDomains
}

// R2BucketMetadata names a bucket: its name and jurisdiction, and
// optionally its account.
type R2BucketMetadata struct {
	Name string `yaml:"name"`
	// Account is the account's name. It is needed only when the token can
	// see several accounts.
	Account string `yaml:"account"`
	// Jurisdiction is default or eu; empty means default.
	Jurisdiction string `yaml:"jurisdiction"`
}

// BucketJurisdiction returns the bucket's jurisdiction, default when the
// manifest does not write one.
func (m R2BucketMetadata) BucketJurisdiction() string {
	if m.Jurisdiction == "" {
		return JurisdictionDefault
	}
	return m.Jurisdiction
}

// R2BucketSpec holds the fields cf-infra manages. Field names are the
// API's in snake_case (ADR-008). A field that is not written is neither
// compared nor changed (ADR-001).
type R2BucketSpec struct {
	// LocationHint is sent when the bucket is created, and compared with the
	// location read back afterwards; a location cannot change.
	LocationHint  *string          `yaml:"location_hint"`
	ManagedDomain *R2ManagedDomain `yaml:"managed_domain"`
	CORS          *[]CORSRule      `yaml:"cors"`
	Lifecycle     *[]LifecycleRule `yaml:"lifecycle"`
	// CustomDomains are owned per domain: the ones written are attached or
	// changed, the others left alone unless reconcile says authoritative.
	CustomDomains *[]R2CustomDomain `yaml:"custom_domains"`
}

// R2CustomDomain is a custom domain of a bucket. Enabled and MinTLS are
// compared only when written; a new one is attached enabled unless the
// manifest says otherwise.
type R2CustomDomain struct {
	Domain  string  `yaml:"domain"`
	Enabled *bool   `yaml:"enabled"`
	MinTLS  *string `yaml:"min_tls"`
}

// MinTLSVersions are the values min_tls takes.
var MinTLSVersions = []string{"1.0", "1.1", "1.2", "1.3"}

// CustomDomainList returns the written custom domains, or none.
func (s R2BucketSpec) CustomDomainList() []R2CustomDomain {
	if s.CustomDomains == nil {
		return nil
	}
	return *s.CustomDomains
}

// R2ManagedDomain is the bucket's r2.dev address.
type R2ManagedDomain struct {
	Enabled *bool `yaml:"enabled"`
}

// CORSRule is one CORS rule. The rules are declared as a whole when
// written, in order: the API keeps the order sent.
type CORSRule struct {
	ID            *string     `yaml:"id"`
	Allowed       CORSAllowed `yaml:"allowed"`
	ExposeHeaders *[]string   `yaml:"expose_headers"`
	MaxAgeSeconds *int        `yaml:"max_age_seconds"`
}

// CORSAllowed is what a CORS rule allows.
type CORSAllowed struct {
	Origins *[]string `yaml:"origins"`
	Methods *[]string `yaml:"methods"`
	Headers *[]string `yaml:"headers"`
}

// CORSMethods are the methods a CORS rule can allow.
var CORSMethods = []string{"GET", "PUT", "POST", "DELETE", "HEAD"}

// LifecycleRule is one lifecycle rule. The rules are declared as a whole
// when written, and named by id: the API sorts them by id.
type LifecycleRule struct {
	ID      string `yaml:"id"`
	Enabled *bool  `yaml:"enabled"`
	// Conditions is required: the API rejects a rule without it.
	Conditions                      *LifecycleConditions      `yaml:"conditions"`
	DeleteObjectsTransition         *LifecycleTransition      `yaml:"delete_objects_transition"`
	AbortMultipartUploadsTransition *LifecycleTransition      `yaml:"abort_multipart_uploads_transition"`
	StorageClassTransitions         *[]StorageClassTransition `yaml:"storage_class_transitions"`
}

// LifecycleConditions select the objects a rule applies to.
type LifecycleConditions struct {
	Prefix *string `yaml:"prefix"`
}

// LifecycleTransition is when a rule acts.
type LifecycleTransition struct {
	Condition *LifecycleCondition `yaml:"condition"`
}

// LifecycleCondition is an age in seconds (type Age) or a date (type
// Date).
type LifecycleCondition struct {
	Type   string  `yaml:"type"`
	MaxAge *int    `yaml:"max_age"`
	Date   *string `yaml:"date"`
}

// StorageClassTransition moves objects to another storage class.
type StorageClassTransition struct {
	Condition    *LifecycleCondition `yaml:"condition"`
	StorageClass string              `yaml:"storage_class"`
}

// Lifecycle condition types.
const (
	ConditionAge  = "Age"
	ConditionDate = "Date"
)

// R2BucketDoc is an R2Bucket with where it was read from.
type R2BucketDoc struct {
	R2Bucket
	Source Source
}
