#!/usr/bin/env bash
set -euo pipefail
umask 077
root=$(cd "$(dirname "$0")/.." && pwd)
covenant=$(cd "${1:-$root/../app-covenant}" && pwd)
test -f "$covenant/go.mod"
work=$(mktemp -d /tmp/rag-contract.XXXXXX)
project="rag-contract-$(basename "$work" | tr '[:upper:].' '[:lower:]-')"
server_pid=
test_pid=
cleanup() {
    result=$?
    trap - EXIT INT TERM
    if [[ -n "$test_pid" ]]; then kill -TERM -- "-$test_pid" 2>/dev/null || true; wait "$test_pid" 2>/dev/null || true; fi
    if [[ -n "$server_pid" ]]; then
        kill -TERM "$server_pid" 2>/dev/null || true
        for _ in {1..50}; do kill -0 "$server_pid" 2>/dev/null || break; sleep 0.1; done
        kill -KILL "$server_pid" 2>/dev/null || true
        wait "$server_pid" 2>/dev/null || true
    fi
    if ! docker compose -f "$root/compose.yaml" -p "$project" --profile test down --volumes --remove-orphans; then result=1; fi
    rm -rf "$work"
    exit "$result"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
export POSTGRES_TEST_PORT=127.0.0.1:0
docker compose -f "$root/compose.yaml" -p "$project" --profile test up -d --wait --wait-timeout 60 postgres-test
port=$(docker compose -f "$root/compose.yaml" -p "$project" port postgres-test 5432)
port=${port##*:}
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -keyout "$work/ca.key" -out "$work/ca.pem" -days 1 -subj /CN=Contract-test-CA >/dev/null 2>&1
for kind in server client; do
    openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -keyout "$work/$kind.key" -out "$work/$kind.csr" -subj "/CN=Contract-test-$kind" >/dev/null 2>&1
    if [[ "$kind" == server ]]; then
        printf 'subjectAltName=DNS:localhost,IP:127.0.0.1\nextendedKeyUsage=serverAuth\n' > "$work/extensions"
    else
        printf 'subjectAltName=URI:spiffe://rag/contract-test\nextendedKeyUsage=clientAuth\n' > "$work/extensions"
    fi
    openssl x509 -req -in "$work/$kind.csr" -CA "$work/ca.pem" -CAkey "$work/ca.key" -CAcreateserial -out "$work/$kind.pem" -days 1 -extfile "$work/extensions" >/dev/null 2>&1
done
(cd "$covenant" && GOCACHE="$root/.tmp/go-build" go build -o "$work/provisioning-conformance" ./cmd/provisioning-conformance)
cd "$root"
GOCACHE="$root/.tmp/go-build" go build -ldflags "-X main.version=contract-fixture" -o "$work/rag" ./cmd/rag
# Avoid inherited application credentials and provider settings in this fixture.
while IFS='=' read -r name _; do [[ "$name" != RAG_* ]] || unset "$name"; done < <(env)
export RAG_ENVIRONMENT=development RAG_DEPLOYMENT_MODE=managed
export RAG_HTTP_ADDRESS=127.0.0.1:0 RAG_PROVISIONING_HTTP_ADDRESS=127.0.0.1:0
export RAG_BASE_URL=http://reserved.localhost:8080
export RAG_DATABASE_URL="postgres://rag_app:rag_app@127.0.0.1:$port/rag?sslmode=disable"
export RAG_DATABASE_MIGRATION_URL="postgres://rag:rag@127.0.0.1:$port/rag?sslmode=disable"
export RAG_WEBHOOK_DATABASE_URL="postgres://rag_webhook:rag_webhook@127.0.0.1:$port/rag?sslmode=disable"
export RAG_PROVISIONING_DATABASE_URL="postgres://rag_provisioner:rag_provisioner@127.0.0.1:$port/rag?sslmode=disable"
export RAG_PROVISIONING_TLS_CERT_FILE="$work/server.pem" RAG_PROVISIONING_TLS_KEY_FILE="$work/server.key"
export RAG_PROVISIONING_CLIENT_CA_FILE="$work/ca.pem" RAG_PROVISIONING_ALLOWED_CLIENT_URI_SANS=spiffe://rag/contract-test,spiffe://rag/contract-rate
# Keep the primary suite below its budget and exhaust the second URI in S-05.
export RAG_PROVISIONING_RATE_LIMIT_PER_URI=500 RAG_PROVISIONING_RATE_LIMIT_WINDOW=15s
"$work/rag" serve >"$work/server.log" 2>&1 &
server_pid=$!
ready=false
for _ in {1..100}; do
    kill -0 "$server_pid" 2>/dev/null || { echo 'Managed fixture stopped before readiness.' >&2; exit 1; }
    address=$(sed -n 's/.*listener=provisioning address=\([^ ]*\).*/\1/p' "$work/server.log" | tail -1)
    if [[ -n "$address" ]] && curl --silent --fail --max-time 1 --cacert "$work/ca.pem" --cert "$work/client.pem" --key "$work/client.key" "https://$address/health/ready" >/dev/null; then ready=true; break; fi
    sleep 0.1
done
[[ "$ready" == true ]] || { echo 'Managed fixture readiness timed out.' >&2; exit 1; }
export RAG_TEST_PROVISIONING_URL="https://$address/v1"
export RAG_TEST_DATABASE_URL="$RAG_DATABASE_MIGRATION_URL"
public_address=$(sed -n 's/.*listener=public address=\([^ ]*\).*/\1/p' "$work/server.log" | tail -1)
export RAG_TEST_PUBLIC_URL="http://$public_address"
export RAG_TEST_CA_KEY="$work/ca.key"
export RAG_TEST_CLIENT_CERT="$work/client.pem" RAG_TEST_CLIENT_KEY="$work/client.key"
export RAG_TEST_COVENANT_BINARY="$work/provisioning-conformance" RAG_TEST_COVENANT_DIR="$covenant"
export RAG_TEST_APP_BINARY="$work/rag"
export RAG_TEST_CONTRACT_REPORT="$root/.tmp/contract-report.json"
# A separate process group lets interruption terminate go test and its children.
setsid env GOCACHE="$root/.tmp/go-build" go test -v -count=1 -race -tags=integration -timeout=7m ./internal/adapter/driving/provisioning -run 'TestManagedContract' &
test_pid=$!
wait "$test_pid"
test_pid=
