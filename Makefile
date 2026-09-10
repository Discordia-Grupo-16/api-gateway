# Discordia API Gateway - development tasks.
#
# CI runs these same targets, so a green pipeline and a green laptop mean the
# same thing.

BINARY      := bin/gateway
PKG         := ./...
COVER_FILE  := coverage.out
# The assignment requires at least 70% coverage on backend services.
COVER_MIN   := 70
IMAGE       := discordia/api-gateway:dev

.DEFAULT_GOAL := help

.PHONY: help
help: ## Show this help
	@grep -hE '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}'

.PHONY: run
run: ## Run the gateway locally, loading .env if present
	@test -f .env || (echo "no .env found; copy .env.example first" && exit 1)
	set -a && . ./.env && set +a && go run ./cmd/gateway

.PHONY: build
build: ## Compile the binary into bin/
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(BINARY) ./cmd/gateway

.PHONY: test
test: ## Run the test suite with the race detector
	go test -race $(PKG)

.PHONY: cover
cover: ## Run the tests and fail below the required coverage
	@go test -race -coverpkg=$(PKG) -coverprofile=$(COVER_FILE) $(PKG)
	@total=$$(go tool cover -func=$(COVER_FILE) | awk '/^total:/ {gsub(/%/,"",$$3); print $$3}'); \
		echo "total coverage: $$total% (minimum $(COVER_MIN)%)"; \
		awk -v got="$$total" -v min="$(COVER_MIN)" 'BEGIN { exit (got+0 >= min+0) ? 0 : 1 }' || \
		(echo "coverage below the required minimum" && exit 1)

.PHONY: cover-html
cover-html: cover ## Open the coverage report in a browser
	go tool cover -html=$(COVER_FILE)

.PHONY: fmt
fmt: ## Format the code
	go fmt $(PKG)

.PHONY: lint
lint: ## Check formatting and run go vet
	@unformatted=$$(gofmt -l . | grep -v '^$$' || true); \
		if [ -n "$$unformatted" ]; then echo "not gofmt'd:"; echo "$$unformatted"; exit 1; fi
	go vet $(PKG)

.PHONY: tidy
tidy: ## Sync go.mod and go.sum
	go mod tidy

.PHONY: vuln
vuln: ## Scan dependencies for known vulnerabilities
	go run golang.org/x/vuln/cmd/govulncheck@latest $(PKG)

.PHONY: docker-build
docker-build: ## Build the container image
	docker build -t $(IMAGE) .

.PHONY: up
up: ## Start the local environment
	docker compose up -d --build

.PHONY: down
down: ## Stop the local environment and remove its volumes
	docker compose down -v

.PHONY: logs
logs: ## Follow the gateway logs
	docker compose logs -f api-gateway

.PHONY: clean
clean: ## Remove build and coverage artifacts
	rm -rf bin $(COVER_FILE) coverage.html
