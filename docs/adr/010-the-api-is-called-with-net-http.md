# ADR-010: The API is called with net/http, not the SDK

## Status

Accepted. Supersedes the first decision of ADR-005, which used the SDK's low-level request methods.

## Context

ADR-005 kept `cloudflare-go` (v7) only for its low-level request methods, because its typed services make lossless read-modify-write hard: their values alone cannot tell an absent field from a null or zero one, and their request types drop fields cf-infra does not model. After that decision the SDK did four things for cf-infra: it set the authentication header and base URL, retried reads and writes, put error responses in a type, and called a hook that counted requests. cf-infra already built every path and body, decoded every response into its own types, and owned the retry policy of non-idempotent writes, paging and the classification of errors.

Found when the first CI run of govulncheck was killed, and checked by running the SDK (v7.16.0):

- `cloudflare.NewClient` reads `CLOUDFLARE_BASE_URL`, `CLOUDFLARE_API_KEY`, `CLOUDFLARE_EMAIL`, `CLOUDFLARE_API_USER_SERVICE_KEY` and `CLOUDFLARE_CUSTOM_HEADERS`. With `CLOUDFLARE_API_KEY` and `CLOUDFLARE_EMAIL` set, every request also carried the Global API Key; with `CLOUDFLARE_BASE_URL` set, requests that carry the token went to that URL. This contradicts ADR-004.
- Retries were split between the SDK (reads and idempotent writes, which it also retried on 409) and cf-infra (429 for non-idempotent writes), with different readings of `Retry-After`. A `Retry-After` was waited out however long it was.
- A 2xx response whose body was not JSON became a plain error, so cf-infra reported it as "no response" and lost the status.
- The root package imports every service package: 137 of the 389 packages cf-infra depended on. govulncheck's symbol scan peaked at 13.4 GB of memory, more than a private repository's runner has.

## Decision

- `internal/cf` sends requests with `net/http`. The base URL is `https://api.cloudflare.com/client/v4/` unless `Options.BaseURL` changes it (tests); the only credential is the token passed in, sent as `Authorization: Bearer`. No environment variable changes the base URL or the credentials. The standard proxy variables (`HTTPS_PROXY`, `NO_PROXY`) still apply, as for any Go program, since a network may need them.
- One retry policy, in that package:
  - Reads and idempotent writes are sent again up to twice after a connection error, 408, 429 or 5xx. 409 is not retried: on the endpoints cf-infra writes, it says the object conflicts, which a second request does not change.
  - Non-idempotent writes (creations and DNS batches) are sent again only after 429, up to five times, whatever the body of the 429 is.
  - The wait is `Retry-After-Ms`, else `Retry-After` in seconds or as an HTTP date, else 0.5 s doubled each time up to 8 s, less up to a quarter as jitter. A wait longer than a minute fails the request instead.
  - The body is marshaled once and sent unchanged on every attempt.
  - Redirects are not followed; a 3xx fails the request. Following a 307 or 308 would send a write again outside these rules.
  - A non-idempotent request gives the transport no way to rewind its body, so `net/http` cannot resend it on its own.
- Every response keeps its status. A 2xx whose body cannot be decoded is reported with its status; for a write its outcome is unknown, since the write was likely applied. A 204 with no body is a success, since 204 has no body by definition (deleting a Worker custom domain answers so).
- A response must start within two minutes of the request, and one attempt, its body included, must finish within five.
- The rest of ADR-005 stands: raw JSON, read-modify-write with a check before each `PUT`, verified writes, and the HTTP fake.

## Alternatives

- Keep the SDK and build its client from `Options` without `NewClient`, which skips the environment. Not chosen: it closes the environment problem but keeps two retry policies, the lost status of unreadable responses, and the 137 packages, for a transport layer that is a hundred lines.
- Keep the SDK and change how govulncheck scans (`-scan=package` or `-mode=binary`, which took 40 MB and 51 MB). Not chosen: it fixes CI alone, and it was not the reason for this decision.
- A retrying HTTP library (`go-retryablehttp`). Rejected: its default policy would again need overriding for non-idempotent writes, for one dependency's worth of saving.
- Copying the SDK's internal request code. Rejected: it is about 650 generated lines with JSON helpers, more than writing the policy above.

## Consequences

- cf-infra owns retries, backoff and timeouts, and tests them against an HTTP server (`internal/cf/client_test.go`).
- Measured after the change: 247 packages instead of 389, an 11.6 MB binary instead of 30.7 MB, and govulncheck's symbol scan in 1.1 GB and 3 s instead of 13.4 GB and 160 s.
- If Cloudflare changes how the API is authenticated or where it is served, cf-infra has to follow by hand. Paths, bodies and response types were cf-infra's already under ADR-005.
- Using a typed service later means importing that service package alone (for example `dns`), not the root client; this decision does not close that door.
- `net/http` resends on its own only requests it can replay: reads and idempotent writes, whose resending this policy allows anyway.
