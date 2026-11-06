package migrations

import "embed"

// Files contains every database migration shipped with the binary.
//
//go:embed *.sql
var Files embed.FS
