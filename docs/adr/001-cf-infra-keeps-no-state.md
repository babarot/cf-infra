# ADR-001: cf-infra keeps no state

## Status

Accepted

## Context

cf-infra manages Cloudflare configuration that a person or a small team owns: DNS records, zone settings, Access applications and policies, and Tunnel ingress. The official Terraform provider and cf-terraforming already cover this, but they bring a state file, a backend, locking and HCL, which is a lot of machinery for a handful of zones.

gh-infra solved the same problem for GitHub by keeping no state: every `plan` reads the live state and compares it with the YAML manifests, and `plan` on a pull request is the only review before `apply` on merge. Its history shows what that design costs when it is not settled from the start: deletion markers were implemented twice and dropped before a reconcile policy was chosen, and exceptions to "leave alone what the manifest leaves out" kept turning up after release.

## Decision

- cf-infra keeps no state file. Cloudflare is the only record of what exists. Every `plan` and `apply` reads the live state.
- Every change keeps three principles, because `plan` is the only review:
  1. `apply` does what `plan` shows, and nothing else. A change the API makes on its own as a consequence of a requested one is shown in the plan before it is applied.
  2. What a manifest leaves out is left alone. A field that is not written is neither compared nor changed. A resource that is not written is not touched. Objects the API replaces whole on `PUT` (Access, Tunnel configurations) are sent whole, with the fields the manifest does not write sent back as they were read (ADR-005).
  3. After `apply`, `plan` shows no changes. One `apply` converges. [ADR-011](011-cf-infra-declares-what-exists.md) states the exceptions: a zone created by `apply`, and a new Worker whose routes wait for its first deploy.
- Deletion is never inferred from the absence of something the manifest does not write. Two kinds of collection are distinguished:
  - A collection of independent entries (the types and names of a zone's DNS records) deletes entries it does not list only when its manifest sets the collection to `authoritative` in `reconcile` (`reconcile: {records: authoritative}`) and the collection is present. The default is `additive`. The vocabulary is the one gh-infra uses.
  - A value that is declared whole when it is written (the records of one type and name, an application's ordered list of policies, a Tunnel's ingress) is replaced by what the manifest lists, without `reconcile`, and the plan shows every entry it removes. Which values are declared whole is recorded where each is decided (ADR-002, ADR-003).
- `import` writes manifests on which `plan` shows no changes right after the import. Something that cannot be read is not written.
- Something that cannot be read (no permission, a feature the plan does not include, a failed or incomplete listing) is reported and its target is left out of the plan. It is never compared as absent or at its default.

## Alternatives

- The Terraform provider, or a state file as Terraform keeps. Rejected. The provider can express everything cf-infra manages, so the reasons are about what it assumes, not what it can do:
  - Whether it keeps an attribute the configuration leaves out depends on how the provider defines each attribute (whether it is computed, its default, its plan modifiers; a DNS record's `proxied` left out is planned back to `false`), and a change made in the dashboard to an attribute it sets is reverted by the next `apply` unless `lifecycle.ignore_changes` names it. cf-infra is meant for accounts where the dashboard stays in use, so it has one rule for every kind: what a manifest does not write is left alone (principle 2).
  - A Tunnel's configuration is replaced whole by the API's `PUT`, so whether a rule's `originRequest` that the HCL does not write survives depends on the provider. cf-infra matches rules and sends back what it does not model (ADR-005).
  - A state file needs a backend, locking and protection for the secrets it holds, which is the overhead cf-infra exists to avoid for a handful of zones. The live state is small enough to read on every run.
  - The provider's resources change with its major versions (v5, generated from the API schema, renamed most of them), and a manifest written for one version has to be migrated.
- Deletion markers in the manifest (`field: null`). Rejected for the reason gh-infra recorded when it dropped them, twice, before merge: a marker expresses only deleting a whole collection, and leaves open how a collection is reconciled. An explicit, narrow declaration of what a written entry replaces (a CNAME's `replaces: [A, AAAA]`, ADR-003) is not such a marker: it names the sets to delete next to what takes their place.

## Consequences

- cf-infra cannot tell "never managed" from "managed and then removed from the manifest". Removing an entry from a manifest leaves it in Cloudflare unless an authoritative collection covers it, or the entry was part of a value declared whole that the manifest still writes.
- Every new field and resource must be checked against the three principles, with a case in the property tests that run plan, apply and plan against a fake API.
- There is no lock. Two runs of `apply` at the same time are not prevented.

## Not decided here

- Applying a saved plan, or checking that the plan applied after a merge is the plan that was reviewed. Execution plans are kept deterministic so that such a check can be added.
