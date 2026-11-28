//go:build !linux

package pluginhost

import "os/exec"

// bindToHost does nothing outside Linux, which has no parent death signal: a
// plugin there only stops when the manager shuts it down.
func bindToHost(*exec.Cmd) {}
