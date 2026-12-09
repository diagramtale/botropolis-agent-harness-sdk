package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/claudecode/claudetoken"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// Config is what Claude Code needs besides harness.Options.
type Config struct {
	// Program is the `claude` binary, by name or path.
	Program string
	// Hook is the gate hook's command line, the bot's own program run as
	// its gate (harness.HookFunc, Hook): Claude Code runs it before every
	// tool call.
	Hook []string
	// Token reads the Mac's one Claude sign-in before each turn;
	// claudetoken.Read, the login Keychain, when nil.
	Token func() (string, error)
	// PreferOwnLogin is set for a bot using claude.ai connectors, which the
	// token may not bring: it uses its own login when it has one, and the
	// token only when it has none.
	PreferOwnLogin bool
	// The turn timeouts (Launcher); the defaults when zero.
	AfterResult, TurnLimit, KillAfter time.Duration
}

// Harness is Claude Code as a harness.Harness: a Launcher, and the gate
// hook it runs.
type Harness struct {
	Launcher
	hook   []string
	signIn string
}

var _ harness.Harness = Harness{}

// Folder is the folder of a bot's home holding its Claude Code
// configuration (CLAUDE_CONFIG_DIR): its login, conversations and memory.
func Folder(home string) string { return filepath.Join(home, "claude") }

// New makes the Claude Code harness of a bot. It fails without a gate
// hook: every tool call must go through the gate.
func New(options harness.Options, config Config) (Harness, error) {
	if options.BotTools.Name == "" || len(options.BotTools.Command) == 0 {
		return Harness{}, errors.New("claudecode: the runtime's MCP server has no name or command")
	}
	settings, err := Settings(config.Hook)
	if err != nil {
		return Harness{}, err
	}
	agents, err := AgentsJSON(options.Agents)
	if err != nil {
		return Harness{}, err
	}
	token := config.Token
	if token == nil {
		token = claudetoken.Read
	}
	return Harness{
		Launcher: Launcher{
			Program:        config.Program,
			ConfigDir:      Folder(options.Home),
			WorkDir:        options.WorkDir,
			Instructions:   options.Instructions,
			Settings:       string(settings),
			MCPServer:      options.BotTools.Command,
			MCPName:        options.BotTools.Name,
			Agents:         agents,
			Env:            options.Env,
			Token:          token,
			PreferOwnLogin: config.PreferOwnLogin,
			AfterResult:    config.AfterResult,
			TurnLimit:      config.TurnLimit,
			KillAfter:      config.KillAfter,
		},
		hook:   config.Hook,
		signIn: options.Command,
	}, nil
}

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

// Auth is the sign-in a turn uses now: this Mac's token, the bot's own
// login, or none.
func (h Harness) Auth() harness.Auth {
	switch h.SignIn() {
	case SignInToken:
		return harness.Auth{SignedIn: true, Who: "this Mac's sign-in (claude-setup)"}
	case SignInLogin:
		return harness.Auth{SignedIn: true, Who: h.Account() + " (its own login)"}
	}
	return harness.Auth{SignIn: claudetoken.NotSignedIn(h.signIn)}
}

// Capabilities: Claude Code steers, brings the person's claude.ai
// connectors, runs subagents and takes an effort.
func (Harness) Capabilities() harness.Capabilities {
	return harness.Capabilities{Steering: true, Connectors: true, Agents: true, Effort: true}
}

// Naming is Claude Code's, the runtime's MCP server's tools the bot's own.
func (h Harness) Naming() harness.Naming { return Naming{BotServer: h.MCPName} }

// Protected are Claude Code's own files and variables: its configuration
// (the login, and settings a tool call could turn hooks off with), save
// its memory of conversations; the settings, skills and MCP servers it
// reads from the work folder; and its sign-in variables.
func (h Harness) Protected() harness.Protected {
	return harness.Protected{
		NoWrite:   []string{h.ConfigDir, filepath.Join(h.WorkDir, ".claude"), filepath.Join(h.WorkDir, ".mcp.json")},
		MayWrite:  []string{filepath.Join(h.ConfigDir, "projects")},
		Names:     []string{"settings.json", "settings.local.json", ".claude", "claude_config_dir", "disableallhooks"},
		Unset:     []string{"CLAUDE_CONFIG_DIR", tokenEnv, "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_ENV_FILE"},
		DenyNamed: map[string][]string{h.WorkDir: {".claude"}},
	}
}

// Probe runs the gate hook on call, as Claude Code would, with the
// harness's environment, and reads its decision back.
func (h Harness) Probe(ctx context.Context, call harness.ToolCall) (harness.Decision, error) {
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
