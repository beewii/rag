package assets

import "embed"

// Files contains the browser assets required by the production binary.
//
//go:embed css/output.css app js vendor fonts
var Files embed.FS
