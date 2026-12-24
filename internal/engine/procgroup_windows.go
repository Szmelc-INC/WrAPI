package engine

import (
	"os/exec"
	"syscall"
)

// ownGroup starts the command in its own process group, so that Ctrl-C in the
// console does not reach it.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}
