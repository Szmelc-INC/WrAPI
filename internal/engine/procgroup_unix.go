//go:build unix

package engine

import (
	"os/exec"
	"syscall"
)

// ownGroup starts the command in its own process group, so that Ctrl-C in the
// terminal does not reach it.
func ownGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
