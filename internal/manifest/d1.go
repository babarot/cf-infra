package manifest

// KindD1Database is a D1 database (ADR-011). A database's name is unique
// in its account. cf-infra creates databases and never deletes them.
const KindD1Database = "D1Database"

// Read replication modes a manifest can write.
const (
	ReadReplicationAuto     = "auto"
	ReadReplicationDisabled = "disabled"
)

// D1Database is a D1 database and the configuration cf-infra manages on
// it.
type D1Database struct {
	APIVersion string             `yaml:"apiVersion"`
	Kind       string             `yaml:"kind"`
	Metadata   D1DatabaseMetadata `yaml:"metadata"`
	Spec       D1DatabaseSpec     `yaml:"spec"`
}

// D1DatabaseMetadata names a database, and optionally its account and the
// jurisdiction it is in.
type D1DatabaseMetadata struct {
	Name string `yaml:"name"`
	// Account is the account's name. It is needed only when the token can
	// see several accounts.
	Account string `yaml:"account"`
	// Jurisdiction is eu, or empty. Unlike a bucket's, it does not name the
	// database: empty means it is not compared, and a database created
	// without it has none.
	Jurisdiction string `yaml:"jurisdiction"`
}

// D1DatabaseSpec holds the fields cf-infra manages. Field names are the
// API's in snake_case (ADR-008). A field that is not written is neither
// compared nor changed (ADR-001).
type D1DatabaseSpec struct {
	// PrimaryLocationHint is sent when the database is created and checked
	// against the create response. The API does not read it back, so it is
	// not compared afterwards (ADR-011).
	PrimaryLocationHint *string            `yaml:"primary_location_hint"`
	ReadReplication     *D1ReadReplication `yaml:"read_replication"`
}

// D1ReadReplication is a database's read replication.
type D1ReadReplication struct {
	// Mode is auto or disabled.
	Mode string `yaml:"mode"`
}

// D1DatabaseDoc is a D1Database with where it was read from.
type D1DatabaseDoc struct {
	D1Database
	Source Source
}
