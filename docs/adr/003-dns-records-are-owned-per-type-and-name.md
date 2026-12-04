# ADR-003: DNS records are owned per type and name

## Status

Accepted

## Context

Several records can share a type and a name (round-robin A records, several TXT records at the apex). Without state, cf-infra cannot tell whether a record value that changed in a manifest replaces an old value or is added beside it. Treating such a change as an addition leaves the old value in place: rewriting an SPF record would leave two SPF records, which breaks SPF.

Measured against the API before this decision:

- The API stores names as lowercase fully qualified names, hostnames in content in lowercase without a trailing dot, and IPv6 addresses in compressed form. TXT content is stored as sent.
- `PUT` replaces a record whole; fields it omits are cleared. `PATCH` changes only the fields it sends.
- With `proxied: true`, the API stores the TTL as automatic, whatever TTL is sent, without an error.
- The batch endpoint is atomic: when any operation in it is rejected, none is applied. It has a maximum number of operations.
- The API rejects a CNAME beside an A, AAAA or another CNAME at the same name, and an identical duplicate. It accepted a CNAME beside TXT, MX, NS, CAA and HTTPS records on a zone that was not yet active; an active zone was not tried.
- Records that Workers and R2 custom domains create are marked read-only.

## Decision

- The unit of ownership is the set of records that share a type and a name. When a manifest writes one record of a type and name, it declares that whole set; values it does not list are deleted, and the plan says so. A type and name the manifest does not write is left alone. `reconcile: {records: authoritative}` on a zone decides only whether unwritten types and names are deleted, and only among a fixed set of types: A, AAAA, CNAME, MX, NS and TXT, the types cf-infra wrote when the format went to v1beta1. The set does not grow when cf-infra learns to write more types, since a new binary would otherwise delete records the same manifest used to leave alone; a later type is deleted only where a manifest lists it (`types`, a compatible addition to come). Records of types cf-infra cannot write are not compared, and the plan counts them.
- Inside a set, records with equal content are paired; when exactly one record is left on each side, its content changes in place; otherwise records are deleted and created, and the plan shows it.
- Manifest values are normalized by the API's rules before comparison, by one implementation shared by validation, planning and import.
- Changes are sent in one batch per zone: deletes, `PATCH` operations for records that stay, and creations. A zone whose changes do not fit one batch is an error at plan rather than split, so that a zone is applied whole or not at all.
- Read-only records are not compared. Records that other systems create without that mark are excluded with `ignore: {records: [...]}` on the zone, keyed by collection like `reconcile`.
- Only combinations the API is known to reject are errors. They are checked twice: against the manifest at validation, and against the state the plan would produce at plan, because a written record can conflict with an unwritten remote one. Combinations the API accepts but RFC 1034 forbids are warnings. In an additive zone, replacing an A record with a CNAME at the same name is such an error, because the unwritten A is left alone: with no state, removing the A from the manifest cannot be told from never having written it. Until a CNAME can name the types it replaces (`replaces: [A, AAAA]`, a compatible addition to come), the error says to delete the A first or to make the zone authoritative.
- `proxied: true` with a TTL other than automatic is an error, both as written and in the state the plan would produce. Turning the proxy on shows the TTL change it causes.

## Alternatives

- Content as part of the identity, with additions only. Rejected: a changed value leaves the old value live.
- Marking owned records with `comment` or `tags`. Rejected: it moves state into a field people edit in the dashboard, adopting existing records would need a write to each, and the Free plan does not allow tags.
- Rejecting every combination RFC 1034 forbids. Rejected: cf-infra must be able to express every state Cloudflare holds, or importing an existing zone would produce a manifest that does not validate.

## Consequences

- A manifest cannot add one value to a type and name it does not otherwise manage, such as one verification TXT among others at the apex. An opt-in additive mode per set can be added later.
- The rules the fake API reproduces (normalization, rejected combinations, the TTL rule, batch atomicity and size) must stay in step with the API, which is why tests can also run against a real test zone.
