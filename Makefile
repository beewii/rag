SHELL := /bin/bash

GOCACHE ?= $(CURDIR)/.tmp/go-build
STATICCHECK_CACHE ?= $(CURDIR)/.tmp/staticcheck
GO := env GOCACHE=$(GOCACHE) go
BINARY := bin/go-saas
TEMPL := tools/templ/bin/templ
SHADCN_TEMPL := tools/shadcn-templ/bin/shadcn-templ
MODD := tools/modd/bin/modd
STATICCHECK := tools/staticcheck/bin/staticcheck
GOVULNCHECK := tools/govulncheck/bin/govulncheck
GO_TOOLS := $(TEMPL) $(SHADCN_TEMPL) $(MODD) $(STATICCHECK) $(GOVULNCHECK)
VERSION ?= dev
COMMIT ?= unknown
BUILD_DATE ?= unknown
LDFLAGS := -s -w \
	-X main.version=$(VERSION) \
	-X main.commit=$(COMMIT) \
	-X main.date=$(BUILD_DATE)

.PHONY: setup tools dev up down roles run-with-env generate assets fmt vet lint architecture vuln shadcn-templ-latest test test-integration test-contract build build-server docker-build verify rename

rename:
	@test -z "$(strip $(MODULE))" || { echo "make rename no longer accepts MODULE; run it without arguments"; exit 1; }
	./scripts/rename.sh

setup: .env
	$(GO) mod download
	$(MAKE) tools
	npm ci

tools: $(GO_TOOLS)

$(TEMPL): go.mod go.sum Makefile
	mkdir -p $(dir $@)
	env GOBIN=$(CURDIR)/$(dir $@) GOCACHE=$(GOCACHE) go install github.com/a-h/templ/cmd/templ

$(SHADCN_TEMPL): go.mod go.sum Makefile
	mkdir -p $(dir $@)
	env GOBIN=$(CURDIR)/$(dir $@) GOCACHE=$(GOCACHE) go install github.com/axadrn/shadcn-templ/v2/cmd/shadcn-templ

$(MODD): go.mod go.sum Makefile
	mkdir -p $(dir $@)
	env CGO_ENABLED=1 GOBIN=$(CURDIR)/$(dir $@) GOCACHE=$(GOCACHE) go install github.com/cortesi/modd/cmd/modd

$(STATICCHECK): go.mod go.sum Makefile
	mkdir -p $(dir $@)
	env GOBIN=$(CURDIR)/$(dir $@) GOCACHE=$(GOCACHE) go install honnef.co/go/tools/cmd/staticcheck

$(GOVULNCHECK): go.mod go.sum Makefile
	mkdir -p $(dir $@)
	env GOBIN=$(CURDIR)/$(dir $@) GOCACHE=$(GOCACHE) go install golang.org/x/vuln/cmd/govulncheck

.env:
	cp .env.dist .env

dev: $(MODD)
	$(MAKE) assets
	$(MAKE) generate
	$(MAKE) up
	$(MAKE) roles
	$(MAKE) run-with-env CMD="go run ./cmd/go-saas migrate up"
	$(MAKE) run-with-env CMD="$(CURDIR)/$(MODD)"

up:
	$(MAKE) run-with-env CMD="docker compose up -d --wait"

down:
	$(MAKE) run-with-env CMD="docker compose down"

roles: .env
	$(MAKE) run-with-env CMD='docker compose exec -T postgres psql -v ON_ERROR_STOP=1 -U $${POSTGRES_USER} -d $${POSTGRES_DB} -f /docker-entrypoint-initdb.d/010-ensure-roles.dev.sql'

run-with-env: .env
	@test -n "$(strip $(CMD))" || { echo 'usage: make run-with-env CMD="command"'; exit 1; }
	@set -euo pipefail; \
	set -a; \
	source ./.env; \
	set +a; \
	$(value CMD)

generate: $(TEMPL)
	env GOCACHE=$(GOCACHE) $(TEMPL) generate

assets:
	env GOCACHE=$(GOCACHE) ./scripts/vendor-templui-assets.sh
	npm run assets:vendor
	npm run css:build

fmt:
	$(GO) fmt ./...

vet:
	$(GO) vet ./...

lint: $(STATICCHECK)
	env GOCACHE=$(GOCACHE) STATICCHECK_CACHE=$(STATICCHECK_CACHE) $(STATICCHECK) ./...

architecture:
	env GOCACHE=$(GOCACHE) ./scripts/check-core-dependencies.sh

vuln: $(GOVULNCHECK)
	env GOCACHE=$(GOCACHE) $(GOVULNCHECK) ./...

shadcn-templ-latest:
	@update=$$($(GO) list -m -u -f '{{with .Update}}{{.Version}}{{end}}' github.com/axadrn/shadcn-templ/v2); \
	if [ -n "$$update" ]; then echo "github.com/axadrn/shadcn-templ/v2 $$update is available"; exit 1; fi

test:
	$(GO) test ./...

# -count=1 because the result depends on a database the Go test cache cannot see.
test-integration:
	@set -euo pipefail; \
	trap 'docker compose --profile test stop postgres-test postgres-restricted-test; docker compose --profile test rm -f -v postgres-test postgres-restricted-test' EXIT; \
	docker compose --profile test up -d --wait postgres-test postgres-restricted-test; \
	test_port="$${POSTGRES_TEST_PORT:-55439}"; \
	restricted_port="$$(docker compose --profile test port postgres-restricted-test 5432)"; \
	restricted_port="$${restricted_port##*:}"; \
	GO_SAAS_TEST_DATABASE_URL="postgres://go_saas:go_saas@localhost:$${test_port}/go_saas?sslmode=disable" \
	GO_SAAS_TEST_RESTRICTED_DATABASE_URL="postgres://go_saas:go_saas@localhost:$${restricted_port}/go_saas?sslmode=disable" \
		$(GO) test -count=1 -tags=integration ./internal/adapter/driven/persistence

COVENANT_DIR ?= ../app-covenant

test-contract: assets generate
	./scripts/test-contract.sh "$(COVENANT_DIR)"

build: assets generate
	$(MAKE) build-server

build-server:
	mkdir -p $(dir $(BINARY))
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/go-saas

docker-build:
	docker build \
		--build-arg VERSION=$(VERSION) \
		--build-arg COMMIT=$(COMMIT) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		-t go-saas:local .

verify: assets generate fmt vet lint architecture vuln test test-integration
	$(MAKE) build-server
