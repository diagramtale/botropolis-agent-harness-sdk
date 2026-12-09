//go:build unix

package claudecode

import (
	"os/exec"
	"syscall"
)

// ownGroup starts command in a process group of its own, which killGroup
// ends whole: an installer or a sign-in starts programs of its own. A
// command made with exec.CommandContext is ended so when ctx ends.
func ownGroup(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if command.Cancel != nil {
		command.Cancel = func() error { return killGroup(command) }
	}
}

// killGroup kills command's process group.
func killGroup(command *exec.Cmd) error {
	return syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
}
