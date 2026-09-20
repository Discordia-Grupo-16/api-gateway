# ADR-0001: An API Gateway as the platform's single entry point

- **Status:** partially superseded by [discordia-docs ADR-0009][adr-0009]
- **Date:** 2026-09-10
- **Deciders:** Grupo 16 — Discordia (owner of INF-10)
- **Related stories:** INF-10 (gateway skeleton), INF-01 (OpenAPI contracts), INF-06 (Pub/Sub client)

> **What changed, 2026-09-20.** This ADR was written before the team resolved
> the open question ADR-0002 had left about how a `POST /servers` gets its
> answer back. [ADR-0009][adr-0009] settled it, and two things below no longer
> hold:
>
> - **The gateway publishes nothing to the bus.** The section *Synchronous to
>   upstreams, asynchronous to the bus* described per-route audit events
>   emitted by the gateway. ADR-0009 §2 rejects that: the event is published by
>   the service that owns the resource, after it commits, so the `producer` of
>   an event always matches its `eventType`. The gateway is no longer a bus
>   client at all.
> - **The synchronous proxy is no longer this repository's decision to make.**
>   It is now the team's, in ADR-0009, and applies to every service — not an
>   argument the gateway makes for itself.
>
> Everything else here still holds and still describes the implementation: the
> gateway as single entry point, the declarative route table, identity
> assertion, rate limiting, the resilience patterns and RFC 7807 errors. The
> body is left unedited on purpose — the team's convention is that an accepted
> ADR is superseded, never rewritten, because why we changed our minds is worth
> as much as the current decision.
>
> [adr-0009]: https://github.com/Discordia-Grupo-16/discordia-docs/blob/main/adr/0009-gateway-proxy-sincronico-para-requests-del-cliente.md

## Context

Discordia is built as several backend services in two languages, each with its
own database, plus three clients — a web app, a mobile app and a backoffice.

The assignment requires *"an API Gateway as the single entry point to the
system, centralising routing to the backend services, session token validation
and rate limiting"*, and requires that choice to be justified here. It also
imposes constraints that land squarely on whatever sits at the edge:

- Real-time messaging over WebSockets, working across **multiple instances** of
  the messaging service.
- Rate limiting on login and password recovery, **per IP and per account**.
- A correlation id propagated between services, real-time connections included.
- Calls between services must contemplate **transient failures**, with Retry and
  Circuit Breaker as the recommended patterns.
- Structured logs with configurable levels, and `/livez` + `/readyz` with
  **distinct semantics**.

Without a gateway, each of these would have to be re-implemented in every
service, in two languages, by six people — and each client would have to know
the address of every service.

## Decision

We adopt a gateway written in Go, and it owns exactly four responsibilities:
**routing, token validation, rate limiting, and cross-cutting concerns**
(CORS, correlation, access logging, uniform errors, upstream resilience). It
holds no business logic and no database.

The specifics, each with its reason:

### Go, with `chi` as the router

Go because the gateway is an I/O-bound proxy: goroutines make thousands of
concurrent connections cheap, including the long-lived WebSocket ones, and the
result is a single static binary in a 17 MB image. It also matches the team's
existing choice of Go for the high-traffic services.

`chi` because it is `net/http` compatible — every handler is a plain
`http.Handler` — so the standard library's `httputil.ReverseProxy`, which
already handles protocol upgrades correctly, works unmodified. A heavier
framework would have bought abstraction we do not need.

### The route table is data, not code

Routes live in `configs/routes.yaml`: path, upstream service, whether a token is
required, whether it is a WebSocket, its rate limit and the event it publishes.

This exists to **decouple the gateway from the OpenAPI contracts (INF-01)**,
which are agreed by the whole team and will keep moving. Adding or protecting an
endpoint is a data change reviewable by anyone, not a Go change. Upstream
addresses stay in environment variables, because topology is versioned and
environment is not.

### The gateway is the only component that asserts identity

It verifies the JWT and forwards the result as `X-User-Id` and `X-User-Role`,
matching the `XUserId`/`XUserRole` parameters identity, community and chat
declare in `ContratosOpenApi/`. Those headers are **stripped from every
inbound request**, public routes included, so a client cannot forge them.

Verification pins the accepted algorithm, which is what makes `alg: none` and
algorithm-confusion attacks impossible; it requires an expiry, a non-empty
`sub` and a non-empty `role` (`JwtClaims` in `identity.yaml` requires both,
and community/chat authorize backoffice-only endpoints against `X-User-Role`).
CP1 uses HS256 with a secret shared with `identity`; the `Verifier` interface
exists so the move to RS256/JWKS in CP2 is an implementation change, not a
redesign.

WebSocket routes additionally accept the token as `?access_token=`, because the
browser WebSocket API cannot set request headers. The parameter is removed
before forwarding and the access log never records query strings, so the token
does not reach an upstream log.

### Rate limiting in two layers

A coarse global allowance protects every route; individual routes tighten it in
the route table — login and registration allow 5 requests per minute against
300 globally.

The caller is keyed **by user id when authenticated and by client IP otherwise**,
which is why authentication runs before the route's limiter: users behind one
NAT do not exhaust each other's allowance. `X-Forwarded-For` is only trusted when
`TRUST_PROXY_HEADERS` says a load balancer sets it; trusting it while directly
exposed would let anyone forge their address.

The per-account limit on login is **`identity`'s to enforce**, not the gateway's:
the account is in the request body, and a gateway that parses bodies to make
routing decisions stops being a gateway.

### Retry and circuit breaker

Retries apply only to safe methods and only to transport errors, with
exponential backoff and full jitter. Replaying a `POST` could create two servers;
retrying a 500 papers over a bug instead of surfacing it.

One circuit breaker per **service** — a service is up or down as a whole. When
one keeps failing the gateway refuses to call it and answers 503 immediately.
Without this, a dead service turns every request into a timeout, the gateway's
connections pile up waiting, and one failure takes the platform with it.

### Synchronous to upstreams, asynchronous to the bus

The assignment requires asynchronous communication between services by default,
with synchronous calls justified here. The gateway's forwarding is the carve-out
the assignment itself names: *a flow that needs an immediate response to complete
the operation the user asked for.* A client waiting on `POST /servers` needs the
created server back; routing that through a queue would mean correlation ids,
reply queues and a timeout policy, to reproduce a request/response the protocol
already provides.

What **does** go on the bus is what nobody is waiting for: the audit events
declared per route, published asynchronously and never able to fail a request.
If the broker is down, users can still log in.

### RFC 7807 for every error

`application/problem+json` with `type: about:blank`. Not required by the
assignment, chosen because it is a published standard the three clients can parse
uniformly, it is the format the chair used in the individual assignment, and it
gives one place to guarantee that causes reach the logs and never the response
body. Each error carries the `requestId`, so a user reporting a failure hands us
the key to their log line.

## Alternatives considered

### No gateway: clients call each service directly

Fewer moving parts and no extra hop. **Discarded**: the assignment requires a
gateway, and the reason is visible in the constraints — token validation, rate
limiting, CORS and correlation would each be reimplemented six times across two
languages, with every client hardcoding the address of every service. The first
change to a service's location would break three clients.

### A managed or off-the-shelf gateway (Kong, Traefik, APISIX, a cloud API Gateway) 

Mature, batteries included, no code to maintain. **Discarded** for three reasons.
The evaluation asks us to justify and defend our own design, and configuring a
product teaches us little about the trade-offs. Free tiers on the cloud options
are tight and rate-limit plugins are usually the paid feature. And the pieces we
actually need — identity injection, per-route events on the bus, WebSocket token
handling — would end up as plugins or sidecars anyway, which is not obviously
less work than 1,500 lines of Go we fully understand.

Worth revisiting in CP3 if operating our own becomes the bottleneck.

### A Backend-for-Frontend per client

A tailored API for web, mobile and backoffice, with per-client response shaping.
**Discarded for CP1**: three services to build and deploy instead of one, by a
team of six with 18 days and no service written yet. The clients' needs are not
divergent enough yet to pay for it. If the mobile app later needs materially
different payloads, a BFF can be added *behind* this gateway without moving it.

### A service mesh (Istio, Linkerd)

Would give retries, circuit breaking, mTLS and distributed tracing for free.
**Discarded**: it requires Kubernetes, which the team has not chosen, and the
operational weight of a mesh exceeds that of the platform it would carry. The two
patterns we actually need are ~200 lines here.

### Request/response over the bus, as the CP0 diagram sketched

The early architecture diagram had the gateway publishing to the bus and reading
responses back. **Discarded**: implementing request/response over a message
broker means correlation ids, per-request reply queues, timeout handling and
head-of-line blocking, to rebuild what HTTP already does — and it would add
latency to every single user-facing call. The diagram should be corrected.

## Consequences

### What this buys us

- One place to change routing, authentication or throttling for the whole
  platform, in one language.
- Domain services stay free of auth, CORS and rate-limiting code, and can trust
  `X-User-Id` because only the gateway can set it.
- The correlation id is minted at the edge, so a single user action is traceable
  across every service and every log line.
- One failing service degrades to a fast 503 on its own routes instead of
  exhausting the gateway and taking the platform down.
- The clients get one base URL and one error format.

### What it costs us

- A single point of failure. Mitigated by keeping the gateway stateless — it can
  run replicated behind a load balancer — and by not letting upstream health
  affect its own readiness.
- One extra network hop on every request.
- A component on the critical path of five other people's work, which is why
  INF-10 is scheduled first.

### What it commits us to

- **The in-memory rate limiter only constrains one process.** Once the gateway
  runs more than one instance, a client evades the limit by landing on another.
  The `Limiter` interface is in place so a Redis-backed implementation drops in.
  **This must be resolved before the cloud deployment (INF-16) scales past one
  instance.**
- HS256 means `identity` and the gateway share a secret. That does not scale past
  one trusted issuer and blocks key rotation without a coordinated redeploy;
  RS256 with JWKS is planned for CP2.
- `configs/routes.yaml` now mirrors `ContratosOpenApi/api-gateway.yaml`
  (INF-01), so it needs updating whenever that contract changes - password
  recovery (story 3), for one, isn't in it yet.
- `go.mod` pins the Pub/Sub client (INF-06) to a commit on
  `feat/inf-06-pubsub-client` rather than a tagged release: `main` on that
  repository is still the empty template. Bump the pin once it merges.

### What would make us revisit this

The gateway becoming a throughput bottleneck under the load tests, or its
maintenance cost exceeding what a managed product would have charged in
configuration.
