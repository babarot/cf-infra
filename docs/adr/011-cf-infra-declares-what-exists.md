# ADR-011: cf-infra declares what exists; content and deployment belong to other tools

## Status

Accepted

## Context

cf-infra manages DNS records, zone settings, Access and Tunnel ingress. ADR-002 left Workers and the resources bound to them to each application's tool (wrangler, or cf with `cloudflare.config.ts`), and did not create zones or Tunnels. The owner wants the account readable as code without opening the dashboard: which Workers, buckets, databases, zones and Tunnels exist, and which hostnames reach them. Creating them is the smaller part; having them declared is the point. The split wanted is the one Terraform and gcloud have for Cloud Run: the infrastructure tool declares the service, and the deploy tool ships the code.

Two tools that declare the same field overwrite each other on every run, and neither can stop the other. What wrangler sends on deploy decides where the line can be (checked in workers-sdk, `packages/deploy-helpers/src/triggers/deploy.ts`):

- Routes, custom domains and cron triggers are sent only when the configuration lists them, and then replace that Worker's whole set. A configuration that lists none leaves them alone.
- The workers.dev setting is sent on every deploy, and defaults to enabled when the configuration has no routes.
- Bindings, variables and compatibility settings are sent with the code on every deploy.
- A binding that names a bucket or database is bound to the one with that name, which is created only when none exists. Nothing is deleted.

For cf, the docs say `cf deploy` uploads and deploys a version, that triggers are applied by `cf workers triggers deploy`, that missing binding targets are provisioned, and that a deploy stops when the remote Worker has changes that conflict with the local build unless `--force` is given. Whether `cf deploy` sends triggers itself, whether it binds an existing resource by name, and what it counts as a conflicting remote change are not confirmed.

The Workers API (beta) defines a create that takes only a name, which would make a Worker without code; this is read from the API definition and has not been called. A Worker custom domain and an R2 custom domain create a DNS record and a certificate on their own, and cannot be attached to a hostname that already has a CNAME.

## Decision

### The line

- cf-infra declares the existence of resources and the configuration that does not change with a deploy. The content (code, data, schema) and its deployment belong to the application's tool.

  | Resource | cf-infra | The application's tool |
  |---|---|---|
  | Worker | existence (name), routes, custom domains | code, bindings, variables, compatibility settings, cron triggers, workers.dev and preview URLs |
  | R2 bucket | existence, location and jurisdiction at creation, CORS, lifecycle rules, r2.dev access, custom domains | objects |
  | D1 database | existence, jurisdiction and location hint at creation, read replication | schema and migrations |
  | Tunnel | existence, ingress | the connector token and running cloudflared |
  | Zone | existence, settings, DNS records | the nameservers at the registrar |

- A field cf-infra writes is not written by the application's tool. An application whose routes or custom domains cf-infra declares lists none in its configuration, and sets workers.dev and preview URLs explicitly (off, unless it means to serve there). The docs of each kind say so. cf-infra cannot prevent the other tool's writes; a difference shows as a change in the next plan.
- The Worker row holds for an application only if its tool passes the checks in Conditions. If a tool overwrites or removes routes and custom domains that cf-infra declares, that application keeps them in its own configuration and cf-infra does not declare them; for cf, a deploy that uses only the version commands (`cf workers versions create`, `cf workers deployments create`) and never the trigger command is the first fallback to check. If code cannot be deployed onto a Worker created without code, cf-infra does not create Workers: a Worker name that does not exist is a plan error, and manifests declare the routes and custom domains of existing Workers only.
- The R2 and D1 rows rest on the application binding the resource cf-infra created. If a tool does not bind by name, the application's configuration names the resource by ID.

### Creation, never deletion

- A resource a manifest writes is planned as a creation only when its absence is established. A listing that may not show everything (a token limited to some zones, a jurisdiction not read) is not absence; the target is reported and left out of the plan, as ADR-001 requires. For zones, a creation needs `metadata.account` and a token that lists every zone of that account; otherwise a zone that is not found stays a plan error, as today. A resource that disappears from the manifests stays in Cloudflare, as everything else cf-infra leaves out does (ADR-001). This holds for every kind, Access included.
- A value that can be set only at creation (a bucket's location and jurisdiction, a database's jurisdiction and location hint) is compared when it can be read back. A difference is a plan error, never a delete and create. A database's location hint is not read back, so it is checked only against the create response.
- A bucket is identified by its jurisdiction and name; the same name can exist in several jurisdictions. A bucket that exists in the manifest's jurisdiction is managed whatever the other jurisdictions hold. Before a bucket is planned as a creation, the name is looked up in every jurisdiction; if it exists in another one, or manifests would create it in two jurisdictions, the creation is a plan error, not a second bucket. A second bucket of the same name is therefore made outside cf-infra and imported.
- Secrets that a create returns (a Tunnel's connector token and credentials) are neither shown nor stored, including where a write's response is compared with the prediction (ADR-005). They are fetched with the tools made for that.
- Creating a zone is a step of its own: it runs first, before Access policies (amending the order of ADR-006), and depends on nothing, since an empty zone exposes nothing. It is the only change the creating `apply` makes for that zone. Every target that names a hostname in it (the zone's records and settings, Access applications, Worker routes, Worker and R2 custom domains, Tunnel ingress) is left out of that plan with a report and follows in the next `apply`, where ADR-006's order and dependencies apply as usual. A created zone therefore needs a second `apply`. This is an exception to "after `apply`, `plan` shows no changes" (ADR-001), because a zone that does not exist yet has no plan or settings to check them against (ADR-009). The creating `apply` prints the nameservers with the instruction to apply again and check the records before changing the nameservers at the registrar, so that a moved domain does not resolve to an empty zone, and to apply once more after the zone is active, so that its settings are sent.
- If the Conditions check shows that an Access application or a custom domain cannot be created for a hostname in a zone that is not active, then, while a zone is known to be missing or not active, an Access application or custom domain whose hostname is in it is a plan error when the plan would create it or move it there. An unchanged one is not touched, and a zone whose status cannot be read does not trigger the rule. This error takes precedence over leaving the target out for a created zone. Planning it would show a write known to fail, and a failed application would stop the zone's whole record batch on every `apply` (ADR-006 makes the zone depend on it, and ADR-003 sends a zone's records as one batch) until activation, which needs the nameserver change. The error says what to do: leave the application or custom domain, and the records and routes of its hostname, out of the manifests; apply the rest; change the nameservers; after activation, add them back in one `apply`, so the application still lands before the record. It also says that a record of that hostname kept in the zone goes live at activation without an Access application, since no application is declared to order it after. For a moved domain, such a hostname is down from the nameserver change until the `apply` after activation.
- A target left out because it waits for a created zone, or because it depends on one that waits, is reported with that cause, so it does not read as a failure. Whether such a plan exits non-zero is decided at implementation.
- cf-infra reads a zone's status. On a zone that is not active yet, settings are left out of the plan with a report, since such a zone rejected settings (ADR-009), and records are still applied; this is an exception to sending settings before records (ADR-006). Settings the Conditions check shows such a zone accepts are sent as usual. Until the next `apply` after activation, the zone serves with Cloudflare's defaults.
- A Tunnel is created with its ingress held by Cloudflare (`config_src: cloudflare`), the only kind cf-infra manages (ADR-002).

### Exposure

- A route or custom domain makes a hostname reachable, so it runs after the Access application that protects the hostname, as Tunnel ingress and DNS records do (ADR-006).
- A custom domain's DNS record and certificate are shown in the plan as changes the API makes on its own (ADR-001). A hostname that is both a custom domain and a record in a Zone manifest, or that has a record the attach would collide with, is a plan error; cf-infra never asks the API to override a record.
- Routing a hostname to a Worker that has never been deployed is a plan error, since the traffic would reach nothing. A new Worker therefore takes two steps: cf-infra creates it, the application deploys, then the next plan adds its routes. A manifest that writes a new Worker with its routes is planned as the creation alone, with the routes left out and reported, as for a new zone. Like a created zone, this is an exception to "after `apply`, `plan` shows no changes" (ADR-001): the routes stay a plan error until the application deploys. A Tunnel created by the same `apply` that routes hostnames to it gets a warning that it serves nothing until a connector runs.
- cf-infra reads, without writing, the workers.dev and preview settings and the deployed state of a Worker it routes to, since the workers.dev and preview addresses reach the Worker without passing Access. A plan that adds a route or custom domain to a Worker with workers.dev or preview enabled, for a hostname and path an Access application protects, errs on the Worker. A plan that makes an Access application protect a hostname (it creates the application, or moves its domain there) that such a Worker answers for, now or after the plan, errs on the application, since the protection would not hold; the Worker's routes and custom domains as they are now count too, because Access is applied first and a later deletion can fail. Protection is judged on the applications' domains after `apply`, declared or not. An application whose path cannot overlap the route's path does not protect it; when overlap cannot be judged, it does. For a wildcard domain, the routes of every zone under it are checked. Both checks run again just before the application or the Worker is written (ADR-005). An exposure the plan does not change (right after `import`, for one) is a warning that says the address reaches the Worker without passing Access. When the Worker's settings or the account's Access applications cannot be read, the Worker's routes and custom domains are left out of the plan; they are never taken as off, deployed, or unprotected. An application's plan that cannot read the Workers it would check (a token without Workers permissions) gets a warning instead, so that managing Access does not need the Workers permissions.
- A bucket with r2.dev access enabled and a custom domain that an Access application protects gets a warning, since r2.dev reaches the bucket without passing Access. Both are written in the manifests and shown in the plan, so it is a warning, not an error. It is judged on the state after `apply`: r2.dev as the manifest writes it, the custom domains the bucket has and the plan attaches, and the applications' domains, declared or not.
- Routes and custom domains are owned per pattern and hostname: cf-infra writes the ones a manifest lists and leaves the others alone, unless the manifest sets the collection to `authoritative`, as a zone's records can be (ADR-003); then the ones of that Worker or bucket it does not list are deleted, with the record and certificate the API removes along with a custom domain shown in the plan. An authoritative collection must be written, `[]` to delete all. A route or custom domain of another Worker is a plan error, never moved. Collections the API replaces whole (a bucket's CORS and lifecycle rules) are declared whole when written (ADR-001).

## Alternatives

- Keep these resources out of scope and only list them with import. Rejected: the account would be readable but not declarable, and nothing could be created from the manifests.
- Take only the buckets and databases no single application owns. Rejected: the line would depend on how many applications use a resource, which changes, and Workers, the resource the owner most wants declared, would stay out.
- Take the whole Worker, code included. Rejected: deploying code is what wrangler and cf do, and cf-infra has no build.
- Delete what disappears from the manifests, or mark deletions in them. Rejected for the reasons in ADR-001; for zones, Tunnels, buckets and databases a wrong delete loses traffic or data.

## Consequences

- This supersedes two parts of ADR-002: "Zones and Tunnels are not created or deleted. A name that does not exist is an error at plan." (zones and Tunnels are now created, never deleted), and "Workers and the resources bound to them stay with each application's `cloudflare.config.ts`" (for Workers, R2 and D1). A mistyped zone or Tunnel name now plans a creation instead of an error; the plan is where it is caught.
- Moving an application to this split is one change on both sides: workers.dev and preview URLs are set explicitly in its configuration before or with removing its routes and custom domains, never after (cf-infra sees an enabled workers.dev only at its next plan), and the routes are added to cf-infra. Until then cf-infra leaves them alone, since its manifests do not write them.
- Moving a hostname from a DNS record to a custom domain needs the record gone first. In an additive zone, removing it from the manifest does not delete it (ADR-003); it is deleted in the dashboard or by an authoritative zone, then the custom domain is attached. The hostname does not resolve between the two.
- The Workers API is in beta and may change.

## Conditions

The decisions above rest on behaviour not yet confirmed. Each is checked before the kind it concerns is implemented, against a test resource; a result that differs changes this ADR first.

- Workers: whether `cf deploy` sends triggers (routes, custom domains, cron, workers.dev, preview) and removes ones its configuration no longer lists; whether it treats routes cf-infra added as conflicting remote changes, and what `--force` then does; whether wrangler and cf deploy code onto a Worker created without code; whether the routes and custom domain APIs accept a Worker never deployed; whether a Worker uploaded by wrangler is readable through the Workers API, with its workers.dev, preview and deployed state; what attaching a custom domain does when the hostname has a record, and which record it creates.
- R2 and D1: whether cf binds an existing bucket or database by name, and on later deploys; whether bucket names are unique across jurisdictions, and how each jurisdiction is listed; whether the `location` read back equals the `locationHint` sent (compared only if it does); whether the default lifecycle rule appears in reads, and whether CORS and lifecycle rules read back as sent; the permissions each call needs.
- Tunnels and zones: whether a Tunnel's create response holds secrets; whether a Tunnel's connections can be read; how to tell that a token lists every zone of an account; what creating a zone returns when the name exists in the same or another account; the plan a new zone gets; which allowlisted settings a zone that is not active accepts, and whether the DNS batch works on it; whether an Access application, a custom domain, a Worker route and Tunnel ingress can be created for a hostname in a zone that is not active (for the first two, see the rule on zones that are not active under Creation, never deletion; the same rule extends to any of the others that cannot be, since a known failure is not planned, and Tunnel ingress would also stop the zone that depends on it).

## Not decided here

- Kind names and manifest shapes, decided per kind.
- KV namespaces, Queues and other binding targets.
