//go:build unix

package pluginhost

import (
	"io/fs"
	"os"
	"syscall"
)

// trustedOwner reports whether root or the account running the host owns
// info: the mode bits say nothing of what the owner itself may do.
func trustedOwner(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && (stat.Uid == 0 || int(stat.Uid) == os.Geteuid())
}
