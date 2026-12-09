package claudecode

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// claudeBins are where Claude Code's installers put the `claude` command,
// besides the PATH's: a program started by an app, not a shell, often
// has none of them on its PATH.
func claudeBins() []string {
	user, _ := os.UserHomeDir()
	return []string{filepath.Join(user, ".local", "bin", "claude"), "/opt/homebrew/bin/claude", "/usr/local/bin/claude"}
}

// claudeInstalls are everything Claude Code's installers put in place:
// the commands of claudeBins, and the folders of versions they link to.
// A shell command may run none of them, installed yet or not.
func claudeInstalls() []string {
	user, _ := os.UserHomeDir()
	return append(claudeBins(), filepath.Join(user, ".claude", "local"), filepath.Join(user, ".local", "share", "claude"))
}

// findProgram is the `claude` program named: a path as it is, a name
// looked up on the PATH and then where the installers put it. found is
// false when it is not there, and the name is returned as it was.
func findProgram(name string) (path string, found bool) {
	if name == "" {
		name = "claude"
	}
	if strings.ContainsRune(name, filepath.Separator) {
		return name, executable(name)
	}
	if path, err := exec.LookPath(name); err == nil {
		return path, true
	}
	if name == "claude" {
		for _, bin := range claudeBins() {
			if executable(bin) {
				return bin, true
			}
		}
	}
	return name, false
}

// executable is whether path is a file this user may run.
func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}

// program is the `claude` the launcher runs, found anew each time, since
// it may be installed while the harness runs.
func (l Launcher) program() string {
	path, _ := findProgram(l.Program)
	return path
}
