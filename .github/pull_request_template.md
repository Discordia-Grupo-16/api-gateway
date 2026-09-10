## What this changes

<!-- One paragraph. What does the reviewer get that they did not have before? -->

## Backlog reference

<!--
Required: the assignment asks every pull request to reference the story or task
that originated it. One PR, one logical change.
-->

Closes: INF-XX / Historia #XX

## How it was verified

- [ ] `make lint` passes
- [ ] `make cover` passes and coverage stays at or above 70%
- [ ] Manually exercised locally (`make up`), describe how below

<!-- Commands or requests you ran, and what you saw. -->

## Checklist

- [ ] No secret, credential or token was added to the code or to the history
- [ ] New environment variables are documented in `.env.example`
- [ ] New or changed routes are reflected in `configs/routes.yaml`
- [ ] Architectural decisions are recorded in `docs/adr/`
