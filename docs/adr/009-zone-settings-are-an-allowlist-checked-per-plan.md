# ADR-009: Zone settings are an allowlist checked per Cloudflare plan

## Status

Accepted

## Context

A zone has dozens of settings, each with its own value form. Measured against the API before this decision, on a Free zone that was not yet active: five settings the API marked `editable` were rejected when their current value was sent back, and whether some settings can be written depends on add-ons as well as on the zone's plan. On an active Free zone, the settings cf-infra was going to manage accepted their current values sent back unchanged.

ADR-001's first principle needs a write that `plan` shows to succeed on `apply`.

## Decision

- Zone settings are a typed allowlist. A key that is not on the list is an error at validation. Each entry records the Cloudflare plans on which it can be written.
- `plan` reads the zone's plan. A zone whose manifest writes a setting its plan cannot write, or a setting the API reports as not editable, is an error at plan. The `editable` flag alone does not decide it.
- The first version supports Free zones only, because no other plan could be tried. Settings whose writability depends on add-ons are kept off the list.
- The settings on the list are those confirmed writable on an active Free zone. The list itself is kept in the code, not in this ADR.

## Alternatives

- Passing any setting ID from the API through. Rejected: values could not be checked, and settings the plan does not allow would be found only at `apply`.
- Trusting the API's `editable` flag. Rejected: it was true for settings the API then refused.

## Consequences

- Each new setting needs its value type and its plans recorded, and a check against a real zone before it is added.
- Zones on paid plans cannot use zone settings until their plans are tried and recorded.
