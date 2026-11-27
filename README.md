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
| **Session token validation** | Verifies the JWT and forwards the identity as headers the upstream can trust |
| **Rate limiting** | A global allowance plus a tighter one per route, keyed by user or by IP |
| **Resilience** | Retry with exponential backoff on safe methods, and a circuit breaker per service |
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
```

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

That starts the gateway, a RabbitMQ instance (the gateway does not use it: it is there for the shared compose, whose services do) and an **echo upstream** standing in
for the real microservices, so the gateway can be exercised end to end before any
of them exists.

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
p = b(json.dumps({"sub":"user-42","email":"me@discordia.test","role":"member",
                  "exp":int(time.time())+3600},separators=(",",":")).encode())
s = b(hmac.new(os.environ["S"].encode(), f"{h}.{p}".encode(), hashlib.sha256).digest())
print(f"{h}.{p}.{s}")')

curl -s -H "Authorization: Bearer $TOKEN" localhost:8080/api/v1/users/me | jq '{path, headers}'
```

The echo upstream reports back `path: /users/me` — the `/api/v1` prefix was
stripped — and the `x-user-id`, `x-user-email` and `x-user-roles` headers the
gateway derived from the verified token.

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
  | `CORS_ALLOWED_ORIGINS` | — | Comma separated; a browser origin not listed is refused. Every environment must list its deployed web-app and backoffice origins |
| `RATE_LIMIT_REQUESTS` / `_WINDOW` | `300` / `1m` | The global allowance |
| `TRUST_PROXY_HEADERS` | `false` | Only enable behind a load balancer that sets `X-Forwarded-For` |

The gateway **validates its configuration at startup and reports every problem
at once**, so a bad deployment fails immediately with a complete diagnosis
instead of one error per restart.

## The route table

Adding an endpoint is a change to `configs/routes.yaml` — no Go code:

```yaml
- path: /api/v1/servers/{serverId}/channels
  methods: [GET, POST]
  service: community        # key under `services`
  auth: required            # `public`, `required` or `ticket` (WebSocket only)
  strip_prefix: /api/v1     # removed before forwarding
  rate_limit:               # optional, tighter than the global allowance
    requests: 30
    window: 1m
  websocket: false          # true for connections that get upgraded
```

The table is validated when it loads: an unknown service, a duplicated route, a
malformed rate limit or an unset `UPSTREAM_*_URL` stops the gateway from
starting.

### The WebSocket ticket

The browser WebSocket API cannot set headers, and a token in the URL ends up in
logs. So the socket is opened with a one-use ticket instead:

1. The client calls `POST /api/v1/ws-ticket` with its access token. The gateway
   answers it itself (`handler: ws-ticket`, no upstream) with
   `{ "data": { "ticket": "...", "expiresIn": 30 } }`.
2. It opens `GET /api/v1/ws?ticket=...`. The route is `auth: ticket`: the gateway
   redeems the ticket, checks that the session was not revoked since, and
   forwards the same `X-User-*` headers as with a JWT.

Tickets live 30 seconds in the shared Redis (`wsticket:<sha256>`), are redeemed
with an atomic `GETDEL`, and are never forwarded upstream. If Redis is down the
handshake is refused with 503 instead of letting anyone in.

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
  "requestId": "5126799a-0938-4706-93ed-b12dbc7e7726"
}
```

`requestId` is the correlation id, echoed in the `X-Request-ID` header and
present on every log line for that request — a user reporting a failure hands us
the key to find it.

It is always a UUID: a client may send its own `X-Request-ID`, but anything that
is not a UUID is replaced by a generated one. The gateway forwards the same
value to every upstream as `X-Correlation-Id`, which is the name `community` and
`chat` read and the one that ends up as the `correlationId` of the events they
publish. A `X-Correlation-Id` sent by the client is dropped.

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
make test     # race detector
make cover    # coverage, fails below the required 70%
make lint     # gofmt check and go vet
make vuln     # known vulnerabilities in the dependency tree
```

Coverage is measured with `-coverpkg=./...` because the meaningful tests are
integration tests through `internal/router`: they drive a real request through
the whole middleware chain into a fake upstream, and per-package coverage would
not credit the code they exercise.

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
| Real API paths | **INF-01** (OpenAPI contracts) | `configs/routes.yaml` is provisional; it covers the CP1 critical path |
| JWT claim names | Owner of `identity` | Both `role` and `roles` are accepted in the meantime |
| Distributed rate limiting | **INF-16** (cloud deployment) | The in-memory limiter only constrains one instance — see the ADR |
| RS256 / JWKS | Out of scope for the final delivery (INF-32) | Known debt. `internal/auth/jwks.go` is a deliberate stub: with `JWT_ALGORITHM=RS256` the gateway refuses to start rather than pass tokens through. HS256 with `JWT_SECRET` is the only supported mode. The stub and `JWT_JWKS_URL` stay so the migration is a change of implementation only |
