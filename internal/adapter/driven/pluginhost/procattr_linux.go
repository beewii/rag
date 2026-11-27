package pluginhost

import (
	"os/exec"
	"syscall"
)

// bindToHost has the kernel kill the plugin when the host dies, even from a
// SIGKILL that leaves Shutdown no chance to run.
//
// The signal fires when the OS thread that started the plugin exits, not the
// process. The Go runtime only retires a thread when a goroutine locked to it
// with runtime.LockOSThread returns without unlocking. The host does not do
// that; code that does would kill every plugin started from that thread.
func bindToHost(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
