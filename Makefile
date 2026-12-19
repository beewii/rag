SHELL := /bin/bash

GOCACHE ?= $(CURDIR)/.tmp/go-build
STATICCHECK_CACHE ?= $(CURDIR)/.tmp/staticcheck
GO := env GOCACHE=$(GOCACHE) go
# OCR runs on indecis, which relies on Go's experimental SIMD: without it the
# vector operations fall back to scalar code. The Dockerfile sets the same.
GOEXPERIMENT ?= simd
export GOEXPERIMENT
BINARY := bin/rag
TEMPL := tools/templ/bin/templ
SHADCN_TEMPL := tools/shadcn-templ/bin/shadcn-templ
MODD := tools/modd/bin/modd
STATICCHECK := tools/staticcheck/bin/staticcheck
GOVULNCHECK := tools/govulncheck/bin/govulncheck
BUF := tools/buf/bin/buf
PROTOC_GEN_GO := tools/protoc-gen-go/bin/protoc-gen-go
PROTOC_GEN_GO_GRPC := tools/protoc-gen-go-grpc/bin/protoc-gen-go-grpc
GO_TOOLS := $(TEMPL) $(SHADCN_TEMPL) $(MODD) $(STATICCHECK) $(GOVULNCHECK) $(BUF) $(PROTOC_GEN_GO) $(PROTOC_GEN_GO_GRPC)
# The plugin SDK is a nested module, outside ./... of the root module.
SDK := pkg/pluginsdk
PROTO_PATH := $(CURDIR)/$(dir $(PROTOC_GEN_GO)):$(CURDIR)/$(dir $(PROTOC_GEN_GO_GRPC)):$(PATH)
VERSION ?= dev
COMMIT ?= unknown
BUILD_DATE ?= unknown
LDFLAGS := -s -w \
	-X main.version=$(VERSION) \
	-X main.commit=$(COMMIT) \
	-X main.date=$(BUILD_DATE)

.PHONY: setup tools dev up down roles ocr-models run-with-env generate proto proto-check plugins assets fmt vet lint architecture vuln shadcn-templ-latest test test-integration test-contract build build-server docker-build verify release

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

$(BUF): go.mod go.sum Makefile
	mkdir -p $(dir $@)
	env GOBIN=$(CURDIR)/$(dir $@) GOCACHE=$(GOCACHE) go install github.com/bufbuild/buf/cmd/buf

$(PROTOC_GEN_GO): go.mod go.sum Makefile
	mkdir -p $(dir $@)
	env GOBIN=$(CURDIR)/$(dir $@) GOCACHE=$(GOCACHE) go install google.golang.org/protobuf/cmd/protoc-gen-go

$(PROTOC_GEN_GO_GRPC): go.mod go.sum Makefile
	mkdir -p $(dir $@)
	env GOBIN=$(CURDIR)/$(dir $@) GOCACHE=$(GOCACHE) go install google.golang.org/grpc/cmd/protoc-gen-go-grpc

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

# The plugins of PLATFORM_PLUGINS get a platform role, the other plugins of
# PLUGINS, the bundled ones by default, a tenant role:
#   make roles PLUGINS="example billing" PLATFORM_PLUGINS=billing
PLATFORM_PLUGINS ?=

roles: .env
	$(MAKE) run-with-env CMD='docker compose exec -T postgres psql -v ON_ERROR_STOP=1 -U $${POSTGRES_USER} -d $${POSTGRES_DB} -f /docker-entrypoint-initdb.d/010-ensure-roles.dev.sql'
	@for plugin in $(sort $(PLUGINS) $(PLATFORM_PLUGINS)); do \
		case " $(PLATFORM_PLUGINS) " in *" $$plugin "*) scope=platform;; *) scope=tenant;; esac; \
		$(MAKE) --no-print-directory run-with-env CMD="docker compose exec -T postgres psql -q -v ON_ERROR_STOP=1 -v plugin=$$plugin -v scope=$$scope -U \$${POSTGRES_USER} -d \$${POSTGRES_DB} -f /scripts/ensure-plugin-role.dev.sql" || exit 1; \
	done

run-with-env: .env
	@test -n "$(strip $(CMD))" || { echo 'usage: make run-with-env CMD="command"'; exit 1; }
	@set -euo pipefail; \
	set -a; \
	source ./.env; \
	set +a; \
	$(value CMD)

generate: $(TEMPL)
	env GOCACHE=$(GOCACHE) $(TEMPL) generate

proto: $(BUF) $(PROTOC_GEN_GO) $(PROTOC_GEN_GO_GRPC)
	@cd $(SDK) && env PATH="$(PROTO_PATH)" $(CURDIR)/$(BUF) lint
	@cd $(SDK) && env PATH="$(PROTO_PATH)" $(CURDIR)/$(BUF) generate

# Generates into a temporary directory and compares, so a stale, missing,
# extra or hand-edited *.pb.go file fails without rewriting the tree.
proto-check: $(BUF) $(PROTOC_GEN_GO) $(PROTOC_GEN_GO_GRPC)
	@set -euo pipefail; \
	generated="$$(mktemp -d)"; \
	trap 'rm -rf "$$generated"' EXIT; \
	cd $(SDK); \
	env PATH="$(PROTO_PATH)" $(CURDIR)/$(BUF) lint; \
	env PATH="$(PROTO_PATH)" $(CURDIR)/$(BUF) generate -o "$$generated"; \
	diff -r <(cd "$$generated" && find . -name '*.pb.go' | sort) <(find . -name '*.pb.go' | sort); \
	while IFS= read -r file; do diff -u "$$generated/$$file" "$$file"; done < <(cd "$$generated" && find . -name '*.pb.go')

assets:
	env GOCACHE=$(GOCACHE) ./scripts/vendor-templui-assets.sh
	npm run assets:vendor
	npm run css:build

fmt:
	$(GO) fmt ./...
	cd $(SDK) && $(GO) fmt ./...

vet:
	$(GO) vet ./...
	cd $(SDK) && $(GO) vet ./...

lint: $(STATICCHECK)
	env GOCACHE=$(GOCACHE) STATICCHECK_CACHE=$(STATICCHECK_CACHE) $(STATICCHECK) ./...
	cd $(SDK) && env GOCACHE=$(GOCACHE) STATICCHECK_CACHE=$(STATICCHECK_CACHE) $(CURDIR)/$(STATICCHECK) ./...

architecture:
	env GOCACHE=$(GOCACHE) ./scripts/check-core-dependencies.sh
	env GOCACHE=$(GOCACHE) ./scripts/check-pluginsdk.sh
	env GOCACHE=$(GOCACHE) ./scripts/test-check-pluginsdk.sh

vuln: $(GOVULNCHECK)
	env GOCACHE=$(GOCACHE) $(GOVULNCHECK) ./...
	cd $(SDK) && env GOCACHE=$(GOCACHE) $(CURDIR)/$(GOVULNCHECK) ./...

shadcn-templ-latest:
	@update=$$($(GO) list -m -u -f '{{with .Update}}{{.Version}}{{end}}' github.com/axadrn/shadcn-templ/v2); \
	if [ -n "$$update" ]; then echo "github.com/axadrn/shadcn-templ/v2 $$update is available"; exit 1; fi

test:
	$(GO) test ./...
	cd $(SDK) && $(GO) test ./...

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
		$(GO) test -count=1 -p 1 -tags=integration ./internal/adapter/driven/persistence ./internal/adapter/driven/amoxtli ./internal/adapter/driven/s3 ./internal/adapter/driven/smb ./internal/adapter/driven/pluginhost ./internal/cli

COVENANT_DIR ?= ../app-covenant

test-contract: assets generate
	./scripts/test-contract.sh "$(COVENANT_DIR)"

build: assets generate
	$(MAKE) build-server
	$(MAKE) plugins

PLUGINS := $(patsubst plugins/%/main.go,%,$(wildcard plugins/*/main.go))

# Also removes built plugins whose source is gone, which serve would still run.
plugins: $(addprefix plugin-,$(PLUGINS))
	@for binary in bin/plugins/*; do \
		[ -e "$$binary" ] || continue; \
		case " $(PLUGINS) " in *" $${binary##*/} "*) ;; *) rm -f -- "$$binary" || exit 1;; esac; \
	done

# Plugins may render templ components, which generate writes.
plugin-%: generate
	mkdir -p bin/plugins && chmod 0755 bin/plugins
	CGO_ENABLED=0 $(GO) build -trimpath -o bin/plugins/$* ./plugins/$*
	chmod 0755 bin/plugins/$*

build-server:
	mkdir -p $(dir $(BINARY))
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/rag
	@# Without the experiment the build succeeds and OCR is only slower.
	@$(GO) version -m $(BINARY) | grep -q 'GOEXPERIMENT=.*simd' || { echo '$(BINARY) is built without GOEXPERIMENT=simd'; exit 1; }

docker-build:
	docker build \
		--build-arg VERSION=$(VERSION) \
		--build-arg COMMIT=$(COMMIT) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		-t rag:local .

release:
	@test -n "$(RELEASE)" || { echo 'usage: make release RELEASE=patch|minor|major|vX.Y.Z'; exit 1; }
	./scripts/release.sh "$(RELEASE)"

verify: assets generate proto-check fmt vet lint architecture vuln test test-integration
	$(MAKE) build-server
	$(MAKE) plugins
