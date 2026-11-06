package assets

import "embed"

// Files contains the browser assets required by the production binary.
//
//go:embed css/output.css vendor
var Files embed.FS
