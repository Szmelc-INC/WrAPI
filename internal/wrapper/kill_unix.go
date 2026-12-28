//go:build unix

package wrapper

import (
	"os/exec"
	"syscall"
)

// killGroup makes a timeout end the program with everything it started.
func killGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
