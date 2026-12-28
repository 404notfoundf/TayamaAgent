//go:build !windows

package runtime

import (
	"os/exec"
	"syscall"
)

func configureShell(command *exec.Cmd, _, _ string) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func configureChild(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killTree(command *exec.Cmd) {
	if command.Process == nil {
		return
	}
	_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
	_ = command.Process.Kill()
}
