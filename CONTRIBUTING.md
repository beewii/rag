# Contributing

Thank you for your interest in RAG. This page explains how to propose a
change. By participating you agree to follow the
[Code of conduct](CODE_OF_CONDUCT.md).

## Before you start

- Read [Product vision](docs/concepts/product-vision.md). A change must
  respect its invariants: source files stay in their source and are never
  stored, RAG keeps only metadata and derived indexes, it never generates
  answers, and every result goes through collection access.
- Search the existing issues. For anything larger than a small fix, open an
  issue first so the approach can be agreed before you write code.
- Report vulnerabilities privately, never in an issue: see
  [SECURITY.md](SECURITY.md).

## Development setup

You need Go 1.27, Node.js 24, Docker with Compose, Bash and Make.

```sh
make setup
make dev
```

[Getting started](docs/development/getting-started.md) describes the local
stack, the development sources and every Make target.
[Testing](docs/development/testing.md) describes the integration and contract
tests.

## Making a change

- Read a package's `doc.go` before changing it: package documentation is
  normative.
- Keep the change focused on one issue, and add tests for the changed
  behavior, including error paths. For web behavior, cover the full HTML
  document and the HTMX fragment.
- Change the database only through a numbered up/down migration pair.
- Never persist or log a source file, extracted text, a snippet, a query or a
  token.
- Never write UI copy in templates or handlers: add a key to
  `internal/i18n/locales/en.json` and translate it in every other catalog.
- Do not edit generated files (`*_templ.go`, `pkg/pluginsdk/pluginv1/*.pb.go`,
  compiled CSS, vendored assets); edit the source and regenerate with
  `make generate`, `make proto` or `make assets`.
- Update the affected page under [docs/](docs/README.md) and `doc.go` in the
  same change.
- Write code, comments, documentation and logs in English, with plain ASCII
  punctuation.

[AGENTS.md](AGENTS.md) holds the complete rule set, which also applies to
coding agents. The guides under [docs/development/](docs/README.md#development)
cover vertical slices, provisioning resources, background jobs and plugins.

## Verification

Run the full gate before opening a pull request. It needs Docker.

```sh
make verify
```

Also run `make docker-build` for Docker, dependency or asset pipeline changes.

## Commits and pull requests

- Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/):
  `feat(scope): ...`, `fix(scope): ...`, `docs: ...`, `build(deps): ...`.
- Open the pull request against `main`, link the issue it closes, and fill in
  the template checklist.
- CI must pass. A maintainer reviews and merges.

## License of contributions

The core is licensed under [AGPL-3.0-only](LICENSE.md) with the
[plugin exception](LICENSE-EXCEPTION), and the plugin SDK in `pkg/pluginsdk`
under Apache-2.0. You agree that your contribution is distributed under the
license of the part of the repository it changes.
