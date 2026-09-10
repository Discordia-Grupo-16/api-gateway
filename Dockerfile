# syntax=docker/dockerfile:1

# --- Build stage -------------------------------------------------------------
# Dependencies are resolved before the sources are copied so that editing code
# does not invalidate the module cache layer.
FROM golang:1.25-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .

# CGO is disabled so the result is a static binary that runs on a distroless
# base. -trimpath keeps build paths out of the binary, -s -w drop the debug
# symbols that only make the image bigger.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build \
      -trimpath \
      -ldflags="-s -w" \
      -o /out/gateway ./cmd/gateway

# --- Runtime stage -----------------------------------------------------------
# distroless carries no shell and no package manager: there is nothing for an
# attacker who gets code execution to pivot with. `nonroot` runs as uid 65532.
FROM gcr.io/distroless/static-debian12:nonroot

WORKDIR /app

COPY --from=build /out/gateway /app/gateway
COPY --from=build /src/configs /app/configs

# Documented defaults; every one of them is overridable at run time.
ENV ENVIRONMENT=production \
    HOST=0.0.0.0 \
    PORT=8080 \
    ROUTES_FILE=/app/configs/routes.yaml

EXPOSE 8080
USER nonroot:nonroot

ENTRYPOINT ["/app/gateway"]
