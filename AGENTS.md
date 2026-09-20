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

## Handling a SAST finding

CI runs `gosec` over this repository and a finding fails the build. There are
exactly two acceptable responses, and "lower the severity threshold" is neither:

1. **Fix it.** The default. Often the finding points at code that is loose even
   when it is not exploitable — `probe()` was flagged for SSRF and the real
   problem was that it never validated `PORT`.
2. **Suppress it with a written justification**, when the rule genuinely does not
   apply:

   ```go
   // #nosec G404 -- non-cryptographic jitter; the value guards no secret
   ```

   The comment must say *why the rule does not apply here*, not that it is
   inconvenient. Anyone on the team has to be able to defend it out loud.

Never exclude a rule globally: the next use of a weak random number generator
might be one that matters.

## Where the decisions live

`docs/adr/` — the architecture decision records. The assignment requires each
one to carry the problem context, the decision, **the alternatives that were
discarded** and the expected consequences. Changing an architectural decision
means writing or superseding an ADR, not editing code quietly.

## What is not yours to decide

Bring these to the weekly rather than picking a default:

- The shape of the JWT claims — shared with the owner of `identity`.
- The public API paths — they come from the OpenAPI contracts (INF-01).
- Whether the gateway ever becomes a bus client again. Since ADR-0009 it is a
  proxy and publishes nothing: events are published by the service that owns
  the resource, after it commits.
- Whether the gateway takes on a new responsibility at all.
