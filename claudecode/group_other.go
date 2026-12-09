//go:build !unix

package claudecode

import "os/exec"

// ownGroup leaves command as it is: ending it ends only it.
func ownGroup(*exec.Cmd) {}

// killGroup kills command.
func killGroup(command *exec.Cmd) error { return command.Process.Kill() }
