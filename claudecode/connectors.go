package claudecode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// connectorsWait bounds `claude mcp list`, which checks each server.
const connectorsWait = time.Minute

// connectorPrefix starts a claude.ai connector's line in `claude mcp
// list`: "claude.ai Gmail: https://… - ✓ Connected".
const connectorPrefix = "claude.ai "

// Connectors are the person's claude.ai connectors that Claude Code, in
// this configuration, lists as connected, by name, such as "Gmail".
func (h *Harness) Connectors(ctx context.Context) ([]string, error) {
	program, found := findProgram(h.Program)
	if !found {
		return nil, errors.New("Claude Code isn't installed")
	}
	if err := os.MkdirAll(h.ConfigDir, 0o700); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, connectorsWait)
	defer cancel()
	command := exec.CommandContext(ctx, program, "mcp", "list")
	command.Dir = h.ConfigDir
	env := h.signInEnv()
	if h.SignIn() == SignInMachine {
		env = without(os.Environ(), signInVars...)
	}
	command.Env = append(env, waitForConnectors)
	out, err := command.Output()
	if err != nil && len(out) == 0 {
		return nil, fmt.Errorf("claude mcp list: %w", err)
	}
	return connectedConnectors(string(out)), nil
}

// connectedConnectors reads the claude.ai connectors listed connected.
func connectedConnectors(list string) []string {
	connectors := []string{}
	for _, line := range strings.Split(list, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), connectorPrefix)
		if !ok {
			continue
		}
		name, status, ok := strings.Cut(rest, ":")
		if !ok || !strings.Contains(status, "✓") {
			continue
		}
		connectors = append(connectors, strings.TrimSpace(name))
	}
	return connectors
}
