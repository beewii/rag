# Releasing

`make release RELEASE=patch` (or `minor`, `major`, or an explicit
`vX.Y.Z[-prerelease]`) runs `scripts/release.sh`. On a `main` without
uncommitted changes and equal to `origin/main`, it computes the next version
from the latest stable `vX.Y.Z` tag, refuses a version that is not greater or
already exists, asks for confirmation (`RELEASE_YES=1` skips it), then pushes
two annotated tags on the same commit atomically: `vX.Y.Z` for the
application and `pkg/pluginsdk/vX.Y.Z`, so that third-party plugins can
`go get` the SDK at that version. A v2 or later release needs the SDK module
path to end in `/v2` first.

The `vX.Y.Z` tag starts the [release workflow](../../.github/workflows/release.yaml).
It checks that the tag points to a commit of `main`, builds the image with the
version, commit and date of the tag, scans it like the `image` CI job, and
only then pushes it to `ghcr.io/beewii/rag` with provenance and SBOM
attestations, and with a GitHub build attestation that anyone can check with
`gh attestation verify oci://ghcr.io/beewii/rag:1.4.2 -R beewii/rag`. The
CycloneDX SBOM is also uploaded as a workflow artifact. A release `v1.4.2` is
tagged `1.4.2`, `1.4`, `1` and `latest`; a `v0` release gets no major tag, and
a prerelease only its exact version. The image is public:
`docker pull ghcr.io/beewii/rag:1.4.2`. GHCR creates a new package as
private, so set its visibility to public once, in the package settings, after
the first release. Deploy it with `RAG_SOURCE_URL` set to the source of the tag, such as
`https://github.com/beewii/rag/tree/v1.4.2`.
