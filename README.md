# API Gateway — Discordia

Single entry point to the Discordia platform. Every request from the web app,
the mobile app and the backoffice arrives here, gets authenticated, throttled
and routed to the microservice that owns it.

> **INF-10** · Grupo 16 · Ingeniería del Software 2 · 2026 2C

---

## Table of contents

- [What it does](#what-it-does)
- [Architecture](#architecture)
- [Prerequisites](#prerequisites)
- [Quick start](#quick-start)
- [Running without Docker](#running-without-docker)
- [Configuration](#configuration)
- [The route table](#the-route-table)
- [Operational values](#operational-values)
- [Monitoring endpoints](#monitoring-endpoints)
- [Error format](#error-format)
- [Testing](#testing)
- [Project layout](#project-layout)
- [Architecture decisions](#architecture-decisions)
- [Pending work](#pending-work)

---

## What it does

| Responsibility | How |
| --- | --- |
| **Routing** | A declarative table maps each public path to an upstream service |
| **Session token validation** | Verifies the JWT, checks it against the revocation blacklist (ADR-0010) and forwards the identity as headers the upstream can trust |
| **Rate limiting** | A global allowance plus a tighter one per route, keyed by user or by IP |
| **Resilience** | Retry on safe methods and a circuit breaker per service |
| **Observability** | Correlation id, structured logs with configurable levels, `/livez` and `/readyz` |
| **Cross-cutting** | CORS for the browser clients, and one uniform error format |

It holds **no business logic and no database**. Anything that needs to know what
a "server" or a "channel" means belongs in a domain service.

## Architecture

```mermaid
flowchart LR
    web["web-app<br/><i>React</i>"] --> gw
    mob["mobile<br/><i>React Native</i>"] --> gw
    bo["backoffice<br/><i>React</i>"] --> gw

    subgraph gw["api-gateway · Go"]
        direction TB
        mw["CORS · correlation id · access log<br/>identity headers stripped · rate limit"]
        authn["JWT verification"]
        rt["route table<br/><i>configs/routes.yaml</i>"]
        px["reverse proxy<br/>retry · circuit breaker"]
        mw --> authn --> rt --> px
    end

    px -->|"HTTP · X-User-Id"| identity["identity<br/><i>FastAPI · PostgreSQL</i>"]
    px -->|"HTTP · X-User-Id"| community["community<br/><i>FastAPI · PostgreSQL</i>"]
    px -->|"HTTP + WebSocket"| chat["chat-and-real-time<br/><i>Go · MongoDB</i>"]
    identity -.->|"events, after commit"| bus[("Pub/Sub<br/><i>RabbitMQ</i>")]
    community -.->|"events, after commit"| bus
    chat -.->|"events, after commit"| bus
```

The gateway itself never touches the bus. Since
[ADR-0009](https://github.com/Discordia-Grupo-16/discordia-docs/blob/main/adr/0009-gateway-proxy-sincronico-para-requests-del-cliente.md)
it resolves every client request as a synchronous proxy, and the event is
published by the service that owns the resource, after it commits.

A request from a client is authenticated once, at the edge. Downstream services
receive the verified identity in `X-User-Id` and never see a raw token — which
is safe precisely because the gateway strips those headers from every inbound
request before adding its own.

## Prerequisites

| Tool | Version | Needed for |
| --- | --- | --- |
| [Go](https://go.dev/dl/) | 1.25 or newer | Building and testing |
| [Docker](https://docs.docker.com/get-docker/) + Compose v2 | any recent | The local environment |
| `make` | any | The task shortcuts (optional) |

Tests use Go's standard [`testing`](https://pkg.go.dev/testing) package with
[`httptest`](https://pkg.go.dev/net/http/httptest); no external test framework
is required.

## Quick start

```bash
git clone git@github.com:Discordia-Grupo-16/api-gateway.git
cd api-gateway
make up          # or: docker compose up -d --build
```

That starts the gateway and an **echo upstream** standing in for the real
microservices, so the gateway can be exercised end to end before any of them
exists. No broker: the gateway is not a bus client.

```bash
curl localhost:8080/livez
curl localhost:8080/readyz

# A protected route without a token
curl -i localhost:8080/api/v1/users/me      # 401, application/problem+json
```

To see the identity injection and prefix stripping, mint a token with the
development secret from `compose.yaml`:

```bash
TOKEN=$(docker run --rm -e S=local-development-secret-change-me python:3-alpine python -c '
import base64, hmac, hashlib, json, os, time
b = lambda d: base64.urlsafe_b64encode(d).rstrip(b"=").decode()
h = b(json.dumps({"alg":"HS256","typ":"JWT"},separators=(",",":")).encode())
p = b(json.dumps({"sub":"user-42","role":"user","iat":int(time.time()),
                  "exp":int(time.time())+3600},separators=(",",":")).encode())
s = b(hmac.new(os.environ["S"].encode(), f"{h}.{p}".encode(), hashlib.sha256).digest())
print(f"{h}.{p}.{s}")')

curl -s -H "Authorization: Bearer $TOKEN" localhost:8080/api/v1/users/me | jq '{path, headers}'
```

The echo upstream reports back `path: /users/me` — the `/api/v1` prefix was
stripped — and the `x-user-id` and `x-user-role` headers the gateway derived
from the verified token, matching the `X-User-Id`/`X-User-Role` parameters
identity, community and chat declare in `ContratosOpenApi/`.

```bash
make logs        # follow the structured logs
make down        # stop everything
```

## Running without Docker

```bash
cp .env.example .env
# set at least JWT_SECRET and the UPSTREAM_*_URL variables
make run
```

## Configuration

Everything is configured through environment variables — no value is hardcoded
and no secret is committed. `.env.example` documents every variable; the ones
that matter most:

| Variable | Default | Purpose |
| --- | --- | --- |
| `ENVIRONMENT` | `development` | `production` switches the logs to JSON |
| `HOST` / `PORT` | `0.0.0.0` / `8080` | Listen address |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `ROUTES_FILE` | `configs/routes.yaml` | The route table |
| `UPSTREAM_*_URL` | — | One address per microservice, referenced by the table |
| `JWT_ALGORITHM` | `HS256` | `RS256` is planned for CP2 |
| `JWT_SECRET` | — | **Required.** Shared with `identity` |
| `CORS_ALLOWED_ORIGINS` | — | Comma separated; a browser origin not listed is refused |
| `UPSTREAM_TIMEOUT` | `5s` | Per-request timeout; routes override it in the table |
| `RATE_LIMIT_REQUESTS` / `_WINDOW` | `300` / `1m` | The global allowance |
| `CIRCUIT_BREAKER_FAILURE_THRESHOLD` | `5` | Consecutive failures that open a breaker |
| `CIRCUIT_BREAKER_COOLDOWN` | `30s` | How long it stays open before probing |
| `TRUST_PROXY_HEADERS` | `false` | Only enable behind a load balancer that sets `X-Forwarded-For` |
| `REDIS_HOST` / `REDIS_PORT` | — | The revocation blacklist `identity` writes on logout (ADR-0010) |
| `REDIS_PASSWORD` / `REDIS_DB` | — / `0` | Credentials for that same instance |

The gateway **validates its configuration at startup and reports every problem
at once**, so a bad deployment fails immediately with a complete diagnosis
instead of one error per restart.

## The route table

Adding an endpoint is a change to `configs/routes.yaml` — no Go code:

```yaml
- path: /api/v1/servers/{serverId}/channels/
  methods: [GET, POST]
  service: community        # key under `services`
  auth: required            # `public` or `required`
  strip_prefix: /api/v1     # removed before forwarding
  rate_limit:               # optional, tighter than the global allowance
    requests: 30
    window: 1m
  websocket: false          # true for connections that get upgraded
```

The table is validated when it loads: an unknown service, a duplicated route, a
malformed rate limit or an unset `UPSTREAM_*_URL` stops the gateway from
starting.

## Operational values

[ADR-0009][adr-0009] §4 fixes the gateway's operating contract and leaves the
concrete numbers to INF-10, to be documented here. These are them, all
overridable through the environment:

| What | Value | Why this one |
| --- | --- | --- |
| Upstream timeout | **5 s** | ADR-0009 §4. Long enough for a domain call, short enough that a hung service does not tie up a client for half a minute |
| Multipart timeout | **30 s** | ADR-0009 §4, for `PUT /users/me/avatar` and `POST /servers`: an image upload over a slow connection legitimately takes longer. Declared per route in `configs/routes.yaml` |
| WebSocket timeout | **none** | A long lived connection by definition. Applying the per-request timeout would drop every chat session after 5 s |
| Breaker threshold | **5 consecutive failures** | Low enough to stop a dead service fast, high enough that a single blip does not open it |
| Breaker cooldown | **30 s**, then 1 probe | A restarting service is usually back within that window; one probe finds out without stampeding it |
| Global rate limit | **300 req/min** per user, or per IP when anonymous | Well above any real client, low enough to blunt a flood |
| Login and registration | **5 req/min** | The assignment requires limiting login by IP and account; the contract declares a 429 on both |
| Invite creation | **30 req/min** | Our own choice, not in the contract: defence against invite spam |
| Retries | **2**, safe methods only, on transport errors | `POST`/`PATCH`/`PUT` are never retried: there is no way to know whether the service committed. **Still wider than ADR-0009 §4**, which asks for one retry on connection errors over `GET` and `DELETE` — pending |

[adr-0009]: https://github.com/Discordia-Grupo-16/discordia-docs/blob/main/adr/0009-gateway-proxy-sincronico-para-requests-del-cliente.md

## Monitoring endpoints

The two have deliberately different semantics and share no logic:

| Endpoint | Question it answers | Checks |
| --- | --- | --- |
| `GET /livez` | Is the process alive? | Local only — no I/O at all. A failure means the container should be restarted |
| `GET /readyz` | Can the gateway do its job? | Its own critical dependencies. A failure means traffic should go elsewhere |

`/readyz` also **reports** the circuit breaker state of every upstream, but a
failing upstream does not make the gateway unready: pulling it out of rotation
because `community` is down would take login down too.

```json
{
  "status": "ready",
  "checks": {},
  "upstreams": { "identity": "closed", "community": "open", "chat": "closed" }
}
```

Neither endpoint is rate limited, and neither appears in the access log.

## Error format

Every error is [RFC 7807](https://datatracker.ietf.org/doc/html/rfc7807) problem
details, served as `application/problem+json`:

```json
{
  "type": "about:blank",
  "title": "Unauthorized",
  "status": 401,
  "detail": "A valid access token is required to call this endpoint.",
  "instance": "/api/v1/users/me",
  "correlationId": "5126799a-0938-4706-93ed-b12dbc7e7726"
}
```

`correlationId` is echoed in the `X-Correlation-Id` header and
present on every log line for that request — a user reporting a failure hands us
the key to find it.

It is always a UUID: a client may send its own `X-Correlation-Id` to continue a
trace started elsewhere, but anything that is not a UUID is replaced by a
generated one. The gateway forwards that value to every upstream under the same
name, which is what `community` and `chat` read and what ends up as the
`correlationId` of the events they publish.

| Status | When |
| --- | --- |
| `401` | Missing, malformed or untrusted token |
| `404` / `405` | No route matches the path, or not with that verb |
| `429` | Over the allowance; carries `Retry-After` |
| `502` / `504` | The upstream could not be reached, or did not answer in time |
| `503` | The upstream's circuit breaker is open — the gateway is failing fast |

Causes are logged, never disclosed in the response.

## Testing

```bash
make test      # race detector
make cover     # coverage, fails below the required 70%
make lint      # gofmt check and go vet
make security  # known vulnerabilities (govulncheck) and SAST (gosec)
```

`make security` runs exactly what CI runs, pinned to the same analyser versions,
so a finding shows up on your machine rather than on a red pipeline. When gosec
reports something, the two acceptable responses — fix it, or suppress it with a
written justification — are described in [AGENTS.md](AGENTS.md#handling-a-sast-finding).

Coverage is measured with `-coverpkg=./...` because the meaningful tests are
integration tests through `internal/router`: they drive a real request through
the whole middleware chain into a fake upstream, and per-package coverage would
not credit the code they exercise.

It is also measured with `-p 1`, and that is still not quite enough. With
`-coverpkg=./...` the merged profile occasionally comes out wrong and the
reported total drops on code that did not change: we have measured 70.4% and
77.2% against a true figure of 88.9%, from identical commits. It is rare —
roughly three bad readings in twenty-five runs — and we have not pinned the
trigger: it is not the test cache and it is not `-race`, both ruled out by
measurement.

**A single low reading is a profile bug, not a coverage regression: re-run
before believing it.** The gate sits at 70% and one outlier landed at 70.4%,
close enough to turn CI red by accident, so it is tracked in
[Pending work](#pending-work) rather than tolerated.

## Project layout

```
cmd/gateway/          entrypoint: wiring and graceful shutdown
configs/routes.yaml   the route table
internal/
  auth/               JWT verification behind a Verifier interface
  config/             environment configuration and the route table loader
  health/             /livez and /readyz
  middleware/         correlation, access log, recovery, auth, CORS, rate limit
  observability/      structured logger and correlation id
  problem/            RFC 7807 responses
  proxy/              reverse proxy, identity injection, resilience
  ratelimit/          token bucket limiter
  resilience/         circuit breaker and retry transport
  router/             assembles everything from the route table
docs/adr/             architecture decision records
```

## Architecture decisions

- [ADR-0001 — An API Gateway as the platform's single entry point](docs/adr/0001-api-gateway-as-single-entry-point.md)

Contributing conventions and the invariants not to break are in
[AGENTS.md](AGENTS.md).

## Pending work

Tracked so nothing here is mistaken for finished:

| What | Blocked on | Notes |
| --- | --- | --- |
| Flaky coverage measurement | — | Rare runs report a much lower total on unchanged code (70.4% seen against a true 88.9%). Cause not yet found; `-p 1` reduced it, the test cache and `-race` are ruled out |
| Retry policy | — | ADR-0009 §4 asks for one retry on connection errors over `GET` and `DELETE`; today it is two retries on any transport error over `GET`/`HEAD`/`OPTIONS`. Current behaviour is the more conservative of the two, so this is conformance, not risk |
| Message history route | `chat` implementing it (CP2, story 16) | `GET /api/v1/channels/{channelId}/messages` is in the gateway contract but `chat` serves only `/ws` today |
| Password recovery route | INF-01 adding it to `api-gateway.yaml` | Needs the same per-IP/per-account rate limit as login |
| Distributed rate limiting | **INF-16** (cloud deployment) | The in-memory limiter only constrains one instance — see the ADR |
| RS256 / JWKS | CP2 | The verifier is pluggable; the RS256 path refuses to start rather than pass tokens through |
