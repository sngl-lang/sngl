package testsql

import (
	"os/exec"
	"syscall"
)

// dieWithParent ends the server with the harness, so one a crashed run left
// does not hold the fixed port the next run starts its own on. The signal is
// the one that lets it shut down cleanly, as Stop's is (server.shutdown).
func dieWithParent(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
