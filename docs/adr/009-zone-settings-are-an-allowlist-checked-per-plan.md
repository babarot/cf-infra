# ADR-009: Zone settings are an allowlist checked per Cloudflare plan

## Status

Accepted

## Context

A zone has dozens of settings, each with its own value form. Measured against the API before this decision, on a Free zone that was not yet active: five settings the API marked `editable` were rejected when their current value was sent back, and whether some settings can be written depends on add-ons as well as on the zone's plan. On an active Free zone, the settings cf-infra was going to manage accepted their current values sent back unchanged.

ADR-001's first principle needs a write that `plan` shows to succeed on `apply`.

## Decision

- Zone settings are a typed allowlist. A key that is not on the list is an error at validation, and so is a value the list does not hold for that key. The values on the list are those a Free zone accepted; a value only other plans accept (`ssl: origin_pull`, `security_level: off`) is an error that says so.
- `plan` reads the zone's plan. A zone whose manifest writes settings on a plan they were not checked on, or changes a setting the API reports as not editable, is an error at plan; a setting that already holds the written value needs no write and is not an error. The `editable` flag alone does not decide it.
- `apply` sends each setting that changes as its own PATCH, in the order of their IDs, before the zone's DNS batch. The first write that does not succeed stops the zone: the remaining settings and the batch are not sent, and the result says which settings were applied.
- The first version supports Free zones only, because no other plan could be tried, so the list records values for the Free plan alone. When another plan is checked, the list gains the plans each value is accepted on. Settings whose writability depends on add-ons are kept off the list, and so are settings whose write changes another setting: `tls_1_3` and `0rtt` change each other, a change the plan would not show (ADR-001). Writing one is an error that says why.
- The settings on the list are those confirmed writable on an active Free zone. The list itself is kept in the code, not in this ADR.

## Alternatives

- Passing any setting ID from the API through. Rejected: values could not be checked, and settings the plan does not allow would be found only at `apply`.
- Trusting the API's `editable` flag. Rejected: it was true for settings the API then refused.

## Consequences

- Each new setting needs its value type and its plans recorded, and a check against a real zone before it is added.
- Zones on paid plans cannot use zone settings until their plans are tried and recorded.
