# Bundled plugins

Each subdirectory is one bundled plugin: an AGPL `package main` program of the
root module, built by `make plugins` into `bin/plugins/<name>` and by the image
into `/plugins/<name>`. The directory name is the plugin name. This file keeps
the directory in Git when no plugin is bundled. See
[docs/plugins.md](../docs/plugins.md).
