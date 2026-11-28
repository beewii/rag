package pluginhost

import (
	"os/exec"
	"syscall"
	"testing"
)

func TestBindToHostSetsTheParentDeathSignal(t *testing.T) {
	cmd := exec.Command("true")
	bindToHost(cmd)
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.Pdeathsig != syscall.SIGKILL {
		t.Fatalf("SysProcAttr = %+v", cmd.SysProcAttr)
	}
}
