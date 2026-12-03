# Command line

`rag` is one binary with Cobra subcommands. Every command reads its configuration from `RAG_*` variables only; see [Configuration](../operations/configuration.md).

## Commands

```sh
go run ./cmd/rag serve
go run ./cmd/rag worker
go run ./cmd/rag migrate up
go run ./cmd/rag migrate down
go run ./cmd/rag migrate down --all
go run ./cmd/rag migrate version

go run ./cmd/rag provision ensure \
  --tenant-id 00000000-0000-0000-0000-000000000101 \
  --tenant-slug demo --tenant-name "Demo tenant" \
  --domain demo.localhost \
  --organization-id 00000000-0000-0000-0000-000000000102 \
  --organization-slug main --organization-name "Main organization"

go run ./cmd/rag source-credentials rotate
go run ./cmd/rag index retire-profile <profile>
go run ./cmd/rag version
```

The optional member group requires `--member-id`, `--member-email`, and
`--member-display-name` together. `--member-tenant-role` and
`--member-organization-role` both default to `owner`: nothing else can appoint
the first tenant owner, and without one the tenant console has no reachable
route. The command uses `RAG_PROVISIONING_DATABASE_URL`, composes the same
ensure use cases as the JSON API, and never prints email or display name.
