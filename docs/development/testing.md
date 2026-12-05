# Testing and continuous integration

Run focused tests while developing, for example `go test ./internal/adapter/driving/http -run TestName`, and `make verify` before opening a pull request.

## Integration tests

`make test-integration` owns four isolated Compose services with tmpfs data
directories and fixed test-only credentials, and always removes them. In
`postgres-test`, `rag` is the bootstrap superuser, which the main suite
uses for owner fixtures. In `postgres-restricted-test`, `rag` owns the
database as a `NOSUPERUSER NOBYPASSRLS` role, as in production, and focused
tests check principal resolution and orphan purge under forced RLS, and the
provisioning of tenant index schemas. `s3-test` is a versitygw S3-compatible
server on loopback, with versioning, which the S3 connector tests reach
through `RAG_TEST_S3_ENDPOINT`. `smb-test` is a Samba server on loopback,
configured by `scripts/smb/`, which the SMB connector tests reach through
`RAG_TEST_SMB_ADDRESS`. The same target runs the plugin manager tests against
real plugin processes, and a `serve` end-to-end test that reads the
environment of its plugin from `/proc` (Linux only).
Both PostgreSQL services run the image of `compose.yaml` unless
`POSTGRES_TEST_IMAGE` names another one. The Integration job of CI runs
twice: on that image, and on the oldest supported server, PostgreSQL 17 with
pgvector 0.8.2, which its matrix pins. To reproduce the second run, pass that
image: `make test-integration POSTGRES_TEST_IMAGE=<image of the matrix>`.
`make verify` includes this gate, so Docker is an explicit verification
dependency. The GitHub Actions jobs call the same repository targets, except
that the `image` job builds the same Dockerfile through Buildx to use its cache.

CI keeps one cache per job for the Go modules, `.tmp/go-build` and
`.tmp/staticcheck`, keyed on the Go version and both `go.sum` files, and the BuildKit
layers of the image in the GitHub Actions cache. Tests that depend on something
outside the Go test cache, such as a database, must pass `-count=1` to keep
running against a restored cache.

The OCR tests that need the models run
when `RAG_TEST_OCR_MODELS` names their directory, with `pdftoppm` and
`pdfinfo` installed. The Checks job installs Poppler, downloads and checks the
models of the pinned release with `scripts/dev/ocr-models.sh`, caches them per
version and runs them. Without the variable, they are skipped.

## Contract tests

`make test-contract COVENANT_DIR=../app-covenant` builds that directory's harness
and starts a real managed instance with temporary mTLS certificates and a
separate Compose project using an ephemeral PostgreSQL port. It requires
Docker Compose, OpenSSL, curl, and setsid. Readiness is bounded; exit, error,
and interruption clean up the process, certificates, and Compose resources.
The technical integration test verifies the five tenancy writes, durable values,
unchanged timestamps on retries, conflicts, and tenant isolation. Separately,
it runs the `provisioning` profile scenarios S-01-S-13 with all certificate
variants and a second authorized URI for rate-limit checks. Every applicable
provisioning assertion
must pass and the harness must exit with code 0. Nonconformance, blocked
coverage, transport failures and invalid reports fail the target. The full
report is retained in `.tmp/contract-report.json`. Fixtures use disposable data
and are removed after the run.

Deferred assertions concern GET, ETag and event capabilities or observations
unavailable to the black-box runner. PostgreSQL tests additionally check rejected
writes without mutation, stable timestamps and owner protection across concurrent
provisioning and console writes. The `provisioning` profile verifies only the
runner's applicable assertions;
full contract behavior requires application tests. Application extensions do
not become part of the common contract through this integration.

## Continuous integration

The [CI workflow](../../.github/workflows/ci.yaml) runs four independent jobs in parallel:
`checks`, `integration`, `contract` and `image`, which builds and scans the production
image. One failure hides no other result. The jobs run on GitHub-hosted
`ubuntu-latest` runners: the repository is public, so a pull request from a fork
must never run on a self-hosted machine. The `contract` job checks out App Covenant at
immutable commit `c2296d73736f30b612cb2c3963cb50be16cda113` into `.tmp/app-covenant`
and runs `make test-contract COVENANT_DIR=.tmp/app-covenant`.
The JSON report is uploaded when available, including on test failure, and
retained for 30 days. Updating the contract requires an explicit revision change.
The pinned runner supports the `provisioning` profile. Publish App Covenant
changes before updating the SHA on this page and in the workflow, then validate
the conformance check on pull requests and `main`. Verify local paired changes
with `make test-contract COVENANT_DIR=../app-covenant`.

App Covenant is checked out anonymously, without credentials, so pull requests
from forks run this check too.
