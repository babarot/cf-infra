# ADR-008: Manifest names follow the Cloudflare API

## Status

Accepted

## Context

gh-infra renamed manifest fields several times in its first releases and carries deprecated aliases for them. Names that users write are hard to change once released.

## Decision

- A field that models a Cloudflare API field has the API's name, in snake_case (`proxied`, `ttl`, `session_duration`, `always_use_https`), so that the API documentation can be read beside a manifest.
- Kinds are PascalCase nouns (ADR-002). Fields that describe how cf-infra compares rather than what Cloudflare holds (`reconcile`, `ignore`) sit outside `spec`, as gh-infra's `reconcile` does, and use gh-infra's vocabulary (`additive`, `authoritative`).
- References by name use the name of the thing referred to (`tunnel`, `policies`).
- A zone setting keeps the value form the API uses. An on or off setting is written `on` or `off`, not as a boolean, so that values match the API documentation.
- A released name is changed only with a deprecated alias that keeps the old name working.

## Alternatives

- Names chosen for readability rather than taken from the API. Rejected: each would need a mapping and a decision, and readers would have to translate between the manifest and the API documentation.
- Booleans for on or off settings. Not chosen: it would read better in YAML but add a translation for every such setting and differ from the API documentation.

## Consequences

- Where the API's name is awkward, the manifest inherits it.
- Unquoted `on` and `off` are booleans in YAML 1.1. cf-infra reads setting values as strings, which gives `"on"` and `"off"` (tried with v4.0.0), and `import` writes them quoted. Tools that read YAML 1.1, such as some linters, may still warn about unquoted values.
