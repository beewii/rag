Closes #

## Summary

<!-- What changes and why, in a few lines. -->

## Checklist

- [ ] `make verify` passes locally (and `make docker-build` for Docker, dependency or asset changes).
- [ ] Tests cover the changed behavior, including error paths; web changes cover the full document and the HTMX fragment.
- [ ] Database changes come as a numbered up/down migration pair.
- [ ] New UI copy is a key in `internal/i18n/locales/en.json`, translated in every catalog.
- [ ] Generated files were regenerated, not edited by hand.
- [ ] No source file, extracted text, snippet or token is persisted or logged, and document access goes through the effective access service.
- [ ] The affected `docs/` pages and `doc.go` files are updated.
