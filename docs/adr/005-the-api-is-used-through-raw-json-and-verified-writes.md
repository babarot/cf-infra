# ADR-005: The API is used through raw JSON, read-modify-write and verified writes

## Status

Accepted. Its first decision, the use of the SDK's low-level request methods, is superseded by ADR-010.

## Context

gh-infra called the GitHub CLI in subprocesses and had to own process handling, output parsing and matching error messages; a change in GitHub's wording once disabled its retries. cf-infra uses the official Go SDK, `cloudflare-go`, generated from the OpenAPI description.

Measured against the API before this decision:

- Access applications, Access policies and Tunnel configurations are updated with `PUT`, which replaces the whole object: omitted fields return to their defaults. `PATCH` was refused for applications and Tunnel configurations; policies were not tried. Sending back what `GET` returned converges.
- An application's `GET` embeds the content of its policies.

Read in the SDK's code (v7.16.0):

- Its typed requests for DNS records are unions per record type, and its typed responses cannot tell an absent field from a null or zero one by value alone.
- It retries connection errors and 408, 409, 429 and 5xx responses for every method, including `POST`.

## Decision

- The API is used with raw JSON, in one package that owns paging, the classification of responses and errors, and request counting. Errors are classified by HTTP status and by whether the request may have been applied, never by message text; the Cloudflare error codes are kept on the error for reporting. (This first used the SDK's low-level request methods; ADR-010 replaced them with `net/http`.)
- Objects updated with `PUT` are read, changed only in the fields the manifest writes, and sent back whole. Just before sending, cf-infra reads the object again and compares it with what `plan` saw, field by field where both reads have the field, since a list and a read of one object may not return the same fields; if it changed, that target fails without a write. Application policies are compared and sent as references only.
- When an Access application's domain changes, the hostnames the API derives from the old domain are left out of the body, because the API rejects a body that keeps them. An application whose remote destinations hold hostnames other than its domain is an error at plan when its domain changes, because leaving them out would delete them silently.
- Every write's response is compared with the state cf-infra predicted, from one function that predicts the state after an operation. That function also drives the checks at plan and the API-side changes shown in the plan. An unexpected difference is reported as applied with a different result, not as success. For DNS records that function is the zone's predicted record set. For objects sent back whole (Access, Tunnel) the prediction is the body sent, plus the fields the API sets on its own that the plan shows (an application's destinations after a domain change); every field sent must come back as sent.
- Creations and DNS batches are not retried except after 429. When their outcome is unknown (no response, or 5xx), they are reported as unknown, and the next `plan` reads what happened.
- Tests run against a fake Cloudflare API served over HTTP, which holds state in the API's JSON shapes, fails on requests it does not know, and does not import cf-infra's rules. The same tests can run against a real test zone.

## Alternatives

- The SDK's typed services. Rejected for comparison and write-back: their values alone cannot tell an absent field from a null or zero one (the raw JSON they keep can, but then the typed values add nothing), and their request types drop fields cf-infra does not model.
- Sending `PUT` with only the fields the manifest writes. Rejected: omitted fields would silently return to their defaults.
- A fake behind a Go interface instead of HTTP. Rejected: it cannot catch a wrong path, method or query, which is where hand-built requests go wrong.

## Consequences

- cf-infra builds request paths itself and must keep them in step with the API.
- Every resource updated with `PUT` needs the pre-write check and the whole-object comparison.
- Behavior the fake reproduces must be confirmed against the real API, or the fake and cf-infra can share the same wrong belief.
- DNS records are not read again before the batch. A record changed between `plan` and `apply` (while the plan waits for approval, or while earlier targets run) can be deleted or patched as `plan` saw it; the batch's response then differs from the prediction and is reported as applied with a different result. Reading again would narrow the window, not close it, since the API has no conditional write.
- The pre-write check narrows the same window for Access and Tunnel, and does not close it either.
