package claudecode

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// claudeBins are where Claude Code's installers put the `claude` command,
// besides the PATH's: a program started by an app, not a shell, often
// has none of them on its PATH.
func claudeBins() []string {
	user, _ := os.UserHomeDir()
	return []string{filepath.Join(user, ".local", "bin", "claude"), "/opt/homebrew/bin/claude", "/usr/local/bin/claude"}
}

// versionsDir is the folder of versions Claude Code's native installer
// keeps, each a `claude` named by its version, such as 2.1.330.
func versionsDir() string {
	user, _ := os.UserHomeDir()
	return filepath.Join(user, ".local", "share", "claude", "versions")
}

// claudeInstalls are everything Claude Code's installers put in place:
// the commands of claudeBins, and the folders of versions they link to.
// A shell command may run none of them, installed yet or not.
func claudeInstalls() []string {
	user, _ := os.UserHomeDir()
	return append(claudeBins(), filepath.Join(user, ".claude", "local"), filepath.Join(user, ".local", "share", "claude"))
}

// findProgram is the `claude` program named: a path as it is; a name
// looked up on the PATH, then where the installers put it, then the
// newest of the native installer's versions, the first that is Claude
// Code (isClaudeCode). found is false when there is none, and the name
// is returned as it was.
func findProgram(name string) (path string, found bool) {
	path, found, _ = lookProgram(name)
	return path, found
}

// lookProgram is findProgram, and other the first program of the name
// found that is not Claude Code, such as a shim refusing to run: "" when
// there is none.
func lookProgram(name string) (path string, found bool, other string) {
	if name == "" {
		name = "claude"
	}
	if strings.ContainsRune(name, filepath.Separator) {
		return name, executable(name), ""
	}
	var candidates []string
	if path, err := exec.LookPath(name); err == nil {
		candidates = append(candidates, path)
	}
	if name == "claude" {
		candidates = append(candidates, claudeBins()...)
		if newest := newestVersion(versionsDir()); newest != "" {
			candidates = append(candidates, newest)
		}
	}
	tried := map[string]bool{}
	for _, candidate := range candidates {
		if tried[candidate] || !executable(candidate) {
			continue
		}
		tried[candidate] = true
		if _, ok := isClaudeCode(candidate); ok {
			return candidate, true, other
		}
		if other == "" {
			other = candidate
		}
	}
	return name, false, other
}

// newestVersion is the newest Claude Code in dir, a folder of versions
// named as 2.1.330: "" when there is none.
func newestVersion(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var newest string
	var newestParts []int
	for _, entry := range entries {
		parts, ok := versionParts(entry.Name())
		if !ok || !executable(filepath.Join(dir, entry.Name())) {
			continue
		}
		if newest == "" || newer(parts, newestParts) {
			newest, newestParts = entry.Name(), parts
		}
	}
	if newest == "" {
		return ""
	}
	return filepath.Join(dir, newest)
}

// versionParts are the numbers of a version such as 2.1.330.
func versionParts(name string) ([]int, bool) {
	fields := strings.Split(name, ".")
	parts := make([]int, len(fields))
	for i, field := range fields {
		n, err := strconv.Atoi(field)
		if err != nil || n < 0 {
			return nil, false
		}
		parts[i] = n
	}
	return parts, len(parts) > 0
}

// newer is whether version a is newer than b.
func newer(a, b []int) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return len(a) > len(b)
}

// identified are the programs isClaudeCode ran, by path, kept while the
// file is unchanged.
var identified struct {
	sync.Mutex
	byPath map[string]identity
}

type identity struct {
	modTime time.Time
	size    int64
	version string
	ok      bool
}

// isClaudeCode is whether the program at path is Claude Code, its
// `--version` saying so ("2.1.330 (Claude Code)"), and its version. A
// command of the same name that is not, such as a shim refusing to run,
// is not.
func isClaudeCode(path string) (version string, ok bool) {
	info, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	identified.Lock()
	known, seen := identified.byPath[path]
	identified.Unlock()
	if seen && known.modTime.Equal(info.ModTime()) && known.size == info.Size() {
		return known.version, known.ok
	}
	ctx, cancel := context.WithTimeout(context.Background(), versionWait)
	defer cancel()
	command := exec.CommandContext(ctx, path, "--version")
	command.WaitDelay = time.Second
	out, _ := command.Output()
	said := strings.TrimSpace(string(out))
	ok = strings.Contains(said, "(Claude Code)")
	if ok {
		version = strings.Fields(said)[0]
	}
	if ctx.Err() == nil {
		identified.Lock()
		if identified.byPath == nil {
			identified.byPath = map[string]identity{}
		}
		identified.byPath[path] = identity{modTime: info.ModTime(), size: info.Size(), version: version, ok: ok}
		identified.Unlock()
	}
	return version, ok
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
