# Bundled plugins

Each subdirectory is one bundled plugin: an AGPL `package main` program of the
root module, built by `make plugins` into `bin/plugins/<name>` and by the image
into `/plugins/<name>`. The directory name is the plugin name.

`example` serves one page at `/plugins/example/` for the tenant owner: a
greeting kept in its tenant configuration and a write-only token kept as a
secret, which needs `RAG_PLUGINS_SECRET_KEY`. Its copy lives in its own
`locales/` catalogs. A plugin imports the plugin SDK and third-party modules
only, never another package of the root module. This file keeps
the directory in Git when no plugin is bundled. See
[docs/development/plugins.md](../docs/development/plugins.md).
