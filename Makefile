SHELL := /bin/bash

GOCACHE ?= $(CURDIR)/.tmp/go-build
# indecis-ocr is a private module, fetched over SSH with the key of the
# developer or of CI (GIT_SSH_COMMAND), never through the public proxy.
export GOPRIVATE := github.com/beewii/indecis-ocr
export GIT_CONFIG_COUNT := 1
export GIT_CONFIG_KEY_0 := url.ssh://git@github.com/beewii/indecis-ocr.insteadOf
export GIT_CONFIG_VALUE_0 := https://github.com/beewii/indecis-ocr
STATICCHECK_CACHE ?= $(CURDIR)/.tmp/staticcheck
GO := env GOCACHE=$(GOCACHE) go
BINARY := bin/rag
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

.PHONY: setup tools dev up down roles ocr-models run-with-env generate assets fmt vet lint architecture vuln shadcn-templ-latest test test-integration test-contract build build-server docker-build verify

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
	$(MAKE) run-with-env CMD="go run ./cmd/rag migrate up"
	$(MAKE) run-with-env CMD="$(CURDIR)/$(MODD)"

up:
	$(MAKE) run-with-env CMD="docker compose up -d --wait"

# OCR models of the pinned indecis-ocr release, for the local stack.
OCR_MODELS_DIR ?= $(CURDIR)/.tmp/indecis-ocr-models

ocr-models:
	scripts/dev/ocr-models.sh "$(OCR_MODELS_DIR)"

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

# -count=1 because the result depends on servers the Go test cache cannot see,
# -p 1 because the database packages use the same two clusters.
TEST_SERVICES := postgres-test postgres-restricted-test s3-test smb-test

test-integration:
	@set -euo pipefail; \
	trap 'docker compose --profile test stop $(TEST_SERVICES); docker compose --profile test rm -f -v $(TEST_SERVICES)' EXIT; \
	docker compose --profile test up -d --wait $(TEST_SERVICES); \
	test_port="$${POSTGRES_TEST_PORT:-55439}"; \
	restricted_port="$$(docker compose --profile test port postgres-restricted-test 5432)"; \
	restricted_port="$${restricted_port##*:}"; \
	s3_port="$$(docker compose --profile test port s3-test 7070)"; \
	s3_port="$${s3_port##*:}"; \
	smb_port="$$(docker compose --profile test port smb-test 445)"; \
	smb_port="$${smb_port##*:}"; \
	RAG_TEST_DATABASE_URL="postgres://rag:rag@localhost:$${test_port}/rag?sslmode=disable" \
	RAG_TEST_RESTRICTED_DATABASE_URL="postgres://rag:rag@localhost:$${restricted_port}/rag?sslmode=disable" \
	RAG_TEST_S3_ENDPOINT="http://127.0.0.1:$${s3_port}" \
	RAG_TEST_SMB_ADDRESS="127.0.0.1:$${smb_port}" \
		$(GO) test -count=1 -p 1 -tags=integration ./internal/adapter/driven/persistence ./internal/adapter/driven/amoxtli ./internal/adapter/driven/s3 ./internal/adapter/driven/smb

COVENANT_DIR ?= ../app-covenant

test-contract: assets generate
	./scripts/test-contract.sh "$(COVENANT_DIR)"

build: assets generate
	$(MAKE) build-server

build-server:
	mkdir -p $(dir $(BINARY))
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/rag

# The build fetches indecis-ocr over SSH: the agent of the caller by default,
# or a key, DOCKER_SSH=default=$$HOME/.ssh/id_ed25519.
DOCKER_SSH ?= default
docker-build:
	docker build \
		--ssh $(DOCKER_SSH) \
		--build-arg VERSION=$(VERSION) \
		--build-arg COMMIT=$(COMMIT) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		-t rag:local .

verify: assets generate fmt vet lint architecture vuln test test-integration
	$(MAKE) build-server
