package claudecode

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// InstallScript is Anthropic's native installer of Claude Code, for a Mac
// and Linux: it installs for the user who runs it, with no admin rights,
// and links `claude` in ~/.local/bin.
const InstallScript = "https://claude.ai/install.sh"

// The bounds of an install.
const (
	// installFetchWait bounds fetching the installer script.
	installFetchWait = time.Minute
	// installWait bounds running it: it downloads Claude Code.
	installWait = 15 * time.Minute
	// versionWait bounds `claude --version`.
	versionWait = 15 * time.Second
)

// installer installs Claude Code, one install at a time.
type installer struct {
	// script is the installer's address, InstallScript when empty.
	script string
	// running holds the install under way.
	running sync.Mutex
}

// Installed says whether `claude` is found, and its version.
func (h *Harness) Installed(ctx context.Context) harness.Install {
	return installed(ctx, h.Program)
}

func installed(ctx context.Context, program string) harness.Install {
	path, found := findProgram(program)
	if !found {
		return harness.Install{}
	}
	name := "Claude Code"
	if version, ok := isClaudeCode(path); ok {
		name += " " + version
	}
	return harness.Install{Installed: true, Program: name}
}

// notClaudeCode is the error of a `claude` that is not Claude Code, where
// the installer would put Claude Code: it is never installed over.
func notClaudeCode(path string) error {
	return fmt.Errorf("%s isn't Claude Code (its --version doesn't say so), so I won't install Claude Code over it: install Claude Code where I can find it, such as on the PATH, or remove that file", path)
}

// Install runs Anthropic's installer, fetched over HTTPS and run with
// bash, for the user the harness runs as. What it says goes to the log;
// a failure returns its last lines. An install asked for while one is
// under way waits for it, and one asked for when Claude Code is found
// does nothing.
func (h *Harness) Install(ctx context.Context) (harness.Install, error) {
	h.installer.running.Lock()
	defer h.installer.running.Unlock()
	if got := h.Installed(ctx); got.Installed {
		return got, nil
	}
	if bin := claudeBins()[0]; executable(bin) {
		return harness.Install{}, notClaudeCode(bin)
	}
	if err := runInstaller(ctx, h.installer.script); err != nil {
		return harness.Install{}, err
	}
	got := h.Installed(ctx)
	if !got.Installed {
		if _, _, other := lookProgram(h.Program); other != "" {
			return got, notClaudeCode(other)
		}
		return got, fmt.Errorf("the installer finished, but Claude Code isn't in %s", strings.Join(claudeBins(), " or "))
	}
	log.Printf("installed %s", got.Program)
	return got, nil
}

func runInstaller(ctx context.Context, script string) error {
	if script == "" {
		script = InstallScript
	}
	dir, err := os.MkdirTemp("", "claude-install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "install.sh")
	if err := fetch(ctx, script, file); err != nil {
		return fmt.Errorf("fetching Claude Code's installer: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, installWait)
	defer cancel()
	command := exec.CommandContext(ctx, "bash", file)
	command.Dir = dir
	command.Env = os.Environ()
	ownGroup(command)
	command.WaitDelay = 2 * time.Second
	said := &lastLines{}
	out := io.MultiWriter(said, log.Writer())
	command.Stdout, command.Stderr = out, out
	log.Printf("installing Claude Code with %s", script)
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("Claude Code's installer did not finish: %w", ctx.Err())
		}
		return fmt.Errorf("Claude Code's installer failed (%v): %s", err, said)
	}
	return nil
}

// fetch saves the page at address in file.
func fetch(ctx context.Context, address string, file string) error {
	ctx, cancel := context.WithTimeout(ctx, installFetchWait)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New(response.Status)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	return os.WriteFile(file, data, 0o600)
}

// lastLines keeps the last lines of what a program said, for its error.
type lastLines struct {
	mu   sync.Mutex
	data []byte
}

const lastLinesSize = 600

func (l *lastLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.data = append(l.data, p...)
	if len(l.data) > 4*lastLinesSize {
		l.data = l.data[len(l.data)-lastLinesSize:]
	}
	return len(p), nil
}

func (l *lastLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	said := strings.TrimSpace(string(l.data))
	if len(said) > lastLinesSize {
		said = "…" + said[len(said)-lastLinesSize:]
	}
	if said == "" {
		return "it said nothing"
	}
	return said
}
