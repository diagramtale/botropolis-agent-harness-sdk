package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// Config is what Claude Code needs besides harness.Options.
type Config struct {
	// Program is the `claude` binary, by name or path.
	Program string
	// ConfigDir is Claude Code's configuration folder (CLAUDE_CONFIG_DIR):
	// its login, conversations and memory; Folder(options.Home) when empty.
	// Hosts sharing one sign-in share one.
	ConfigDir string
	// Hook is the command line Claude Code runs before every tool call,
	// a program whose body is RunHook, such as `claude-harness hook`.
	Hook []string
	// Token reads a long-lived sign-in token before each turn; none when
	// nil.
	Token func() (string, error)
	// SignIn is the line telling the person how to sign Claude in, when it
	// is not; "Claude isn't signed in." when empty.
	SignIn string
	// MachineLogin lets turns use the machine's own Claude Code sign-in
	// and configuration when it is signed in there (Launcher).
	MachineLogin bool
	// InstallScript is the address of the installer Install runs;
	// Anthropic's (InstallScript) when empty.
	InstallScript string
	// The turn timeouts (Launcher); the defaults when zero.
	AfterResult, TurnLimit, KillAfter time.Duration
}

// Harness is Claude Code as a harness.Harness: a Launcher, and the gate
// its hook reaches through a socket of the harness's (RunHook). Close
// stops serving the gate.
type Harness struct {
	Launcher
	hook   []string
	signIn string
	gate   *gateServer
	// installer installs Claude Code, and signing signs it in (Setup).
	installer installer
	signing   signIn
}

var _ harness.Setup = (*Harness)(nil)

var _ harness.Harness = (*Harness)(nil)

// Folder is the folder of a host's home holding Claude Code's
// configuration, when Config.ConfigDir names none.
func Folder(home string) string { return filepath.Join(home, "claude") }

// New makes the Claude Code harness, and starts serving options.Gate to
// its hook. It fails without a hook: every tool call must go through the
// gate.
func New(options harness.Options, config Config) (*Harness, error) {
	if options.HostTools.Name == "" || len(options.HostTools.Command) == 0 {
		return nil, errors.New("claudecode: the host's MCP server has no name or command")
	}
	settings, err := Settings(config.Hook)
	if err != nil {
		return nil, err
	}
	agents, err := AgentsJSON(options.Agents)
	if err != nil {
		return nil, err
	}
	configDir := config.ConfigDir
	if configDir == "" {
		configDir = Folder(options.Home)
	}
	signIn := config.SignIn
	if signIn == "" {
		signIn = "Claude isn't signed in."
	}
	naming := Naming{HostServer: options.HostTools.Name}
	gate, err := listenGate(naming, options.Gate)
	if err != nil {
		return nil, err
	}
	return &Harness{
		Launcher: Launcher{
			Program:        config.Program,
			ConfigDir:      configDir,
			WorkDir:        options.WorkDir,
			Instructions:   options.Instructions,
			Settings:       string(settings),
			MCPServer:      options.HostTools.Command,
			MCPName:        options.HostTools.Name,
			Servers:        options.Servers,
			Agents:         agents,
			Env:            append(append([]string(nil), options.Env...), gate.env()...),
			Token:          config.Token,
			PreferOwnLogin: options.Connectors,
			MachineLogin:   config.MachineLogin,
			AfterResult:    config.AfterResult,
			TurnLimit:      config.TurnLimit,
			KillAfter:      config.KillAfter,
		},
		hook:      config.Hook,
		signIn:    signIn,
		gate:      gate,
		installer: installer{script: config.InstallScript},
	}, nil
}

// Close stops serving the gate: a hook still running is refused.
func (h *Harness) Close() error { return h.gate.close() }

// AgentsJSON is Claude Code's --agents JSON for agents; empty for none.
func AgentsJSON(agents []harness.Agent) (string, error) {
	if len(agents) == 0 {
		return "", nil
	}
	defined := map[string]map[string]any{}
	for _, agent := range agents {
		definition := map[string]any{"description": agent.Description, "prompt": agent.Prompt}
		if agent.Model != "" {
			definition["model"] = agent.Model
		}
		if agent.Effort != "" {
			definition["effort"] = agent.Effort
		}
		if len(agent.Tools) > 0 {
			definition["tools"] = agent.Tools
		}
		defined[agent.Name] = definition
	}
	data, err := json.Marshal(defined)
	return string(data), err
}

// Auth is the sign-in a turn uses now: a long-lived token, the claude.ai
// login of its configuration, or none.
func (h *Harness) Auth() harness.Auth {
	switch h.SignIn() {
	case SignInToken:
		return harness.Auth{SignedIn: true, Who: "a long-lived Claude token"}
	case SignInMachine:
		if who, _ := h.MachineAccount(); who != "" {
			return harness.Auth{SignedIn: true, Who: who + " (this machine's claude.ai login)"}
		}
		return harness.Auth{SignedIn: true, Who: "this machine's claude.ai login"}
	case SignInLogin:
		return harness.Auth{SignedIn: true, Who: h.Account() + " (claude.ai login)"}
	}
	return harness.Auth{SignIn: h.signIn}
}

// Capabilities: Claude Code steers, brings the person's claude.ai
// connectors, runs subagents, takes an effort, and is installed and
// signed in without a terminal.
func (*Harness) Capabilities() harness.Capabilities {
	return harness.Capabilities{Steering: true, Connectors: true, Agents: true, Effort: true, Setup: true}
}

// Naming is Claude Code's, the host's MCP server's tools the host's.
func (h *Harness) Naming() harness.Naming { return Naming{HostServer: h.MCPName} }

// Protected are Claude Code's own files and variables: its configuration
// (the login, and settings a tool call could turn hooks off with), save
// its memory of conversations; the settings, skills and MCP servers it
// reads from the work folder; its sign-in variables, and the gate
// socket's; and its programs, Claude Code and the hook's, which no shell
// command may run.
//
// With MachineLogin, the machine's own configuration is protected alike,
// signed in there yet or not, as the host reads Protected once.
func (h *Harness) Protected() harness.Protected {
	noWrite := []string{h.ConfigDir, filepath.Join(h.WorkDir, ".claude"), filepath.Join(h.WorkDir, ".mcp.json")}
	mayWrite := []string{filepath.Join(h.ConfigDir, "projects")}
	if h.MachineLogin {
		dir, file := machineConfig()
		noWrite = append(noWrite, dir, file)
		mayWrite = append(mayWrite, filepath.Join(dir, "projects"))
	}
	return harness.Protected{
		NoExec:    h.programs(),
		NoWrite:   noWrite,
		MayWrite:  mayWrite,
		Names:     []string{"settings.json", "settings.local.json", ".claude", "claude_config_dir", "disableallhooks"},
		Unset:     []string{"CLAUDE_CONFIG_DIR", tokenEnv, "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_ENV_FILE", GateSocketEnv, GatePIDEnv},
		DenyNamed: map[string][]string{h.WorkDir: {".claude"}},
	}
}

// Probe runs the hook on call, as Claude Code would, with the harness's
// environment, and reads its decision back: the call goes through the
// gate socket to the gate.
func (h *Harness) Probe(ctx context.Context, call harness.ToolCall) (harness.Decision, error) {
	cwd := call.Cwd
	if cwd == "" {
		cwd = h.WorkDir
	}
	input, err := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       call.Name,
		"tool_input":      call.Input,
		"cwd":             cwd,
	})
	if err != nil {
		return harness.Decision{}, err
	}
	out, err := runHook(ctx, h.hook, h.Env, input)
	if err != nil {
		return harness.Decision{}, err
	}
	return readDecision(out)
}

// programs are the programs of this harness: wherever Claude Code's
// installers put it, whether it is there yet or not, as Install may put
// it there while the harness runs and the host reads Protected once;
// and those that exist: Claude Code as Config.Program names it, and the
// hook's program, each also by its real path, and Claude Code's by the
// folder of versions its installer keeps beside the one linked.
func (h *Harness) programs() []string {
	var programs []string
	add := func(path string) {
		if path != "" && !slices.Contains(programs, path) {
			programs = append(programs, path)
		}
	}
	for _, install := range claudeInstalls() {
		add(install)
	}
	candidates := append([]string{h.Program}, claudeInstalls()...)
	if len(h.hook) > 0 {
		candidates = append(candidates, h.hook[0])
	}
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if !strings.ContainsRune(candidate, filepath.Separator) {
			found, err := exec.LookPath(candidate)
			if err != nil {
				continue
			}
			candidate = found
		}
		if _, err := os.Stat(candidate); err != nil {
			continue
		}
		add(candidate)
		real, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			continue
		}
		if dir := filepath.Dir(real); filepath.Base(dir) == "versions" {
			real = dir
		}
		add(real)
	}
	return programs
}
