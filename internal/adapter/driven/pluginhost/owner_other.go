//go:build !unix

package pluginhost

import "io/fs"

// trustedOwner accepts every owner outside Unix-like systems, which the
// package does not target.
func trustedOwner(fs.FileInfo) bool { return true }
