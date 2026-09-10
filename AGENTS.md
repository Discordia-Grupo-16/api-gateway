# Working on the API Gateway

Instructions for anyone — a person or an AI assistant — writing code in this
repository. The team owns every line that lands here regardless of what produced
it, and each of us has to be able to defend it.

## What this service is

The single entry point to the Discordia platform. Every client request from the
web app, the mobile app and the backoffice arrives here first. Its
responsibilities, and nothing beyond them:

1. **Routing** — forward each request to the microservice that owns it.
2. **Session token validation** — verify the JWT and assert the caller's identity
   to the services behind it.
3. **Rate limiting** — the platform-wide throttle.
4. **Cross-cutting concerns** — CORS, correlation ids, structured access logs,
   uniform error responses, and the resilience patterns applied to upstream calls.

It holds **no business logic and no database**. If a change here needs to know
what a "server", a "channel" or a "role" *means*, it belongs in a domain service
instead.

## Invariants — do not break these

- **The gateway is the only component that asserts identity.** The inbound
  `X-User-*` headers are stripped on every request and re-added only from a
  verified token. Never forward a client-supplied one.
- **No secret is ever committed.** Configuration comes from the environment;
  `.env.example` documents the variables with no real values. A leaked secret is
  a red line in the assignment and requires rotating it and rewriting history.
- **A gateway that cannot verify tokens must refuse to start** rather than serve
  protected routes unprotected. Startup failures here are deliberate.
- **Routes are data, not code.** Add or change an endpoint in
  `configs/routes.yaml`. If a change needs new Go code in the router, that is a
  signal the route table is missing an attribute.
- **`/livez` and `/readyz` share no logic.** Liveness is local-only; readiness
  checks the gateway's own dependencies. Neither becomes a generic `/health`.
- **Upstream health never fails readiness.** A dead `community` must not pull the
  gateway out of rotation and take login down with it; that is what the circuit
  breaker is for.
- **Never set `WriteTimeout` on the HTTP server.** It would cap the lifetime of
  every WebSocket connection the messaging service depends on.
- **Every error leaves as RFC 7807** `application/problem+json`, built through
  `internal/problem`. Causes go to the logs, never to the response body.

## Commands

```bash
make help     # every target
make run      # run locally, loading .env
make cover    # tests with the race detector and the 70% coverage gate
make lint     # gofmt check and go vet
make up       # docker compose environment with an echo upstream
```

## Conventions

- Code, comments, identifiers and commit messages in **English**.
- Doc comments on every exported symbol, in the style `godoc` expects.
- Comments explain **why**, not what. A comment restating the code is noise.
- Structured logging through `zerolog` only. Never `fmt.Println`.
- Tests state the behaviour they protect. Prefer an integration test through
  `internal/router` over mocking an internal collaborator.
- Failure messages read as `got = X, want Y`, and say why the expectation matters
  when it is not obvious.

## Where the decisions live

`docs/adr/` — the architecture decision records. The assignment requires each
one to carry the problem context, the decision, **the alternatives that were
discarded** and the expected consequences. Changing an architectural decision
means writing or superseding an ADR, not editing code quietly.

## What is not yours to decide

Bring these to the weekly rather than picking a default:

- The shape of the JWT claims — shared with the owner of `identity`.
- The public API paths — they come from the OpenAPI contracts (INF-01).
- The event envelope and naming on the bus — they come from INF-02.
- Whether the gateway takes on a new responsibility at all.
