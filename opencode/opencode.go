// Package opencode runs OpenCode as a harness for a host, one
// `opencode run --format json` a turn, continuing the host's
// conversation by its session.
//
// OpenCode is gated by giving it no tool of its own: its configuration's
// tools setting turns every tool off but those of the turn's MCP servers,
// which takes away its shell, files, web, code mode, automations and
// worktrees, and each MCP server is served through a proxy of the
// harness's program that puts every call to the host's gate first
// (harness/mcpgate): the host's servers, and a shell of the harness's own
// (ShellServer). Behind that, a turn in which OpenCode ran a tool of its
// own anyway is stopped and fails. OpenCode runs on folders of its own
// (its configuration, sign-in and sessions), with the person's own
// configuration, the work folder's and Claude Code's left out.
package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/mcpgate"
)

// Config is what OpenCode needs besides harness.Options.
type Config struct {
	// Program is the `opencode` binary, by name or path; found as
	// Installed says when empty.
	Program string
	// Data is OpenCode's own folder: its configuration, sign-in and
	// sessions; Folder(options.Home) when empty.
	Data string
	// Self is the command line of the harness's program, which OpenCode
	// starts as each MCP server's proxy (`mcp-proxy`) and as the shell
	// (`mcp-shell`): mcpgate.Proxy and mcpgate.Shell are their bodies.
	Self []string
	// SignIn is the line telling the person how to sign OpenCode in, when
	// it is not; "OpenCode isn't signed in." when empty.
	SignIn string
	// Releases is the address of the OpenCode release Install downloads,
	// on GitHub's API; Release when empty.
	Releases string
	// InstallDir is the folder Install puts `opencode` in;
	// ~/.opencode-harness/bin when empty.
	InstallDir string
	// TurnLimit is how long a turn may run, DefaultTurnLimit when zero.
	TurnLimit time.Duration
}

// DefaultTurnLimit bounds a turn.
const DefaultTurnLimit = 30 * time.Minute

// Folder is the folder of a host's home holding OpenCode's own, when
// Config.Data names none.
func Folder(home string) string { return filepath.Join(home, "opencode") }

// sessionFile is the file in the harness's home holding the host's
// conversation's session, which its next turn continues.
const sessionFile = "opencode-session"

// agentName is the agent a turn runs as when it brings its own
// instructions.
const agentName = "host"

// serverName is an MCP server's name as this harness takes it: no '_',
// which ends a server's name in its tools' (Naming).
var serverName = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// Harness is OpenCode as a harness.Harness. Close stops serving the gate.
type Harness struct {
	program      string
	data         string
	signIn       string
	self         []string
	workDir      string
	home         string
	instructions string
	host         harness.MCPServer
	servers      []harness.MCPServer
	env          []string
	turnLimit    time.Duration
	naming       Naming
	// serverNames are the turn's MCP servers: a tool of none of them is
	// OpenCode's own.
	serverNames []string
	gate        *mcpgate.Server
	installer   installer
	signing     signing
	// turns runs one turn at a time: a turn continues the one before.
	turns sync.Mutex
}

var (
	_ harness.Harness       = (*Harness)(nil)
	_ harness.Setup         = (*Harness)(nil)
	_ harness.SignInChooser = (*Harness)(nil)
)

// New makes the OpenCode harness, and starts serving options.Gate to its
// proxies. It fails without Self: every tool call must go through the
// gate.
func New(options harness.Options, config Config) (*Harness, error) {
	if options.HostTools.Name == "" || len(options.HostTools.Command) == 0 {
		return nil, errors.New("opencode: the host's MCP server has no name or command")
	}
	if len(config.Self) == 0 {
		return nil, errors.New("opencode: no program to serve the gate: every tool call must go through it")
	}
	names := map[string]bool{ShellServer: true}
	all := []string{options.HostTools.Name, ShellServer}
	for _, server := range append([]harness.MCPServer{options.HostTools}, options.Servers...) {
		if !serverName.MatchString(server.Name) || names[server.Name] || len(server.Command) == 0 {
			return nil, fmt.Errorf("opencode: the MCP server %q has no command, a name with other than letters, digits and '-', or the name of another", server.Name)
		}
		names[server.Name] = true
		if server.Name != options.HostTools.Name {
			all = append(all, server.Name)
		}
	}
	data := config.Data
	if data == "" {
		data = Folder(options.Home)
	}
	signIn := config.SignIn
	if signIn == "" {
		signIn = "OpenCode isn't signed in."
	}
	turnLimit := config.TurnLimit
	if turnLimit <= 0 {
		turnLimit = DefaultTurnLimit
	}
	naming := Naming{HostServer: options.HostTools.Name}
	gate := options.Gate
	server, err := mcpgate.Listen(func(ctx context.Context, request mcpgate.Request) harness.Decision {
		if gate == nil {
			return harness.Decision{Reason: "the gate could not be reached"}
		}
		call := naming.Call(naming.Name(request.Server, request.Action), request.Input, request.Cwd)
		call.Conversation, call.Held = request.Conversation, request.Held
		return gate.Decide(ctx, call)
	})
	if err != nil {
		return nil, err
	}
	return &Harness{
		program:      config.Program,
		data:         data,
		signIn:       signIn,
		self:         config.Self,
		workDir:      options.WorkDir,
		home:         options.Home,
		instructions: options.Instructions,
		host:         options.HostTools,
		servers:      options.Servers,
		env:          options.Env,
		turnLimit:    turnLimit,
		naming:       naming,
		serverNames:  all,
		gate:         server,
		installer:    installer{releases: config.Releases, dir: config.InstallDir},
	}, nil
}

// Close stops serving the gate: a proxy still asking is refused.
func (h *Harness) Close() error {
	h.signing.end()
	return h.gate.Close()
}

// Capabilities: OpenCode is installed and signed in without a terminal.
// It takes no effort nor message while a turn runs, brings no connectors
// of the person's own, and runs no subagents.
func (*Harness) Capabilities() harness.Capabilities {
	return harness.Capabilities{Setup: true}
}

// Naming is OpenCode's, the host's MCP server's tools the host's.
func (h *Harness) Naming() harness.Naming { return h.naming }

// Started says whether the host's conversation was started.
func (h *Harness) Started() bool {
	session, _ := h.session()
	return session != ""
}

// Forget ends the host's conversation: its next turn starts a new one.
func (h *Harness) Forget() error {
	err := os.Remove(filepath.Join(h.home, sessionFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (h *Harness) session() (string, error) {
	data, err := os.ReadFile(filepath.Join(h.home, sessionFile))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// configVars are the variables choosing OpenCode's configuration and
// folders, which the harness sets itself, and the gate's.
var configVars = []string{
	"OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR", "OPENCODE_CONFIG_CONTENT", "OPENCODE_DB",
	"OPENCODE_DISABLE_PROJECT_CONFIG", "OPENCODE_DISABLE_CLAUDE_CODE", "OPENCODE_DISABLE_AUTOUPDATE",
	"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME",
	mcpgate.SocketEnv, mcpgate.PIDEnv, mcpgate.CwdEnv,
}

// keyVars are the providers' keys OpenCode reads from its environment,
// which no shell command keeps.
var keyVars = []string{
	"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GITHUB_TOKEN", "GH_TOKEN", "OPENROUTER_API_KEY",
	"GOOGLE_GENERATIVE_AI_API_KEY", "GEMINI_API_KEY", "GROQ_API_KEY", "XAI_API_KEY", "MISTRAL_API_KEY",
	"DEEPSEEK_API_KEY", "OPENCODE_API_KEY", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
	"AZURE_API_KEY",
}

// env is OpenCode's environment: the harness's own folders under Data, and
// the person's and the work folder's configuration left out.
func (h *Harness) agentEnv() []string {
	env := without(os.Environ(), configVars...)
	return append(env,
		"XDG_CONFIG_HOME="+filepath.Join(h.data, "config"),
		"XDG_DATA_HOME="+filepath.Join(h.data, "data"),
		"XDG_STATE_HOME="+filepath.Join(h.data, "state"),
		"XDG_CACHE_HOME="+filepath.Join(h.data, "cache"),
		"OPENCODE_DISABLE_PROJECT_CONFIG=1",
		"OPENCODE_DISABLE_CLAUDE_CODE=1",
		"OPENCODE_DISABLE_AUTOUPDATE=1",
	)
}

// Auth says whether a turn can run: OpenCode is signed in to an account
// in its own folder.
func (h *Harness) Auth() harness.Auth {
	names := h.accounts(context.Background())
	if len(names) == 0 {
		return harness.Auth{SignIn: h.signIn}
	}
	return harness.Auth{SignedIn: true, Who: "OpenCode sign-in (" + strings.Join(names, ", ") + ")"}
}

// accountsWait bounds `opencode auth list`.
const accountsWait = 15 * time.Second

// accounts are the names of the integrations OpenCode is signed in to, as
// `opencode auth list --format json` lists them; none when it can't say.
func (h *Harness) accounts(ctx context.Context) []string {
	program, found := findProgram(h.program, h.installer.folder())
	if !found {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, accountsWait)
	defer cancel()
	command := exec.CommandContext(ctx, program, "auth", "list", "--format", "json")
	command.Dir = h.data
	command.Env = h.agentEnv()
	if err := os.MkdirAll(h.data, 0o700); err != nil {
		return nil
	}
	out, err := command.Output()
	if err != nil {
		return nil
	}
	var integrations []struct {
		Name        string            `json:"name"`
		ID          string            `json:"id"`
		Connections []json.RawMessage `json:"connections"`
	}
	if json.Unmarshal(out, &integrations) != nil {
		return nil
	}
	var names []string
	for _, integration := range integrations {
		if len(integration.Connections) == 0 {
			continue
		}
		name := integration.Name
		if name == "" {
			name = integration.ID
		}
		names = append(names, name)
	}
	return names
}

// Protected are OpenCode's own: its folder (its sign-in and sessions,
// and a configuration a tool call could add a server or a tool to), the
// files it reads from the work folder, its configuration variables, the
// providers' keys and the gate's, and its programs and the harness's,
// which no shell command may run.
func (h *Harness) Protected() harness.Protected {
	return harness.Protected{
		NoRead:    []string{filepath.Join(h.data, "data"), filepath.Join(h.data, "config")},
		NoExec:    h.programs(),
		NoWrite:   []string{h.data, filepath.Join(h.workDir, ".opencode"), filepath.Join(h.workDir, "opencode.json"), filepath.Join(h.workDir, "opencode.jsonc"), filepath.Join(h.workDir, "AGENTS.md")},
		Names:     []string{"opencode.json", "opencode.jsonc", ".opencode", "opencode.db"},
		Unset:     append(append([]string(nil), configVars...), keyVars...),
		DenyNamed: map[string][]string{h.workDir: {".opencode"}},
	}
}

// programs are OpenCode's, wherever Install puts it, installed yet or
// not, and the harness's own program.
func (h *Harness) programs() []string {
	var programs []string
	add := func(path string) {
		if path != "" && !slices.Contains(programs, path) {
			programs = append(programs, path)
		}
	}
	for _, candidate := range append(opencodeBins(h.installer.folder()), h.program, h.self[0]) {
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
		add(candidate)
		if real, err := filepath.EvalSymlinks(candidate); err == nil {
			add(real)
		}
	}
	return programs
}

// serverTool splits tool, <server>_<action>, when server is one of the
// turn's MCP servers; ok is false for a tool of OpenCode's own, such as
// "shell" or "generate_image".
func (h *Harness) serverTool(tool string) (server string, action string, ok bool) {
	server, action, ok = SplitTool(tool)
	if !ok || !slices.Contains(h.serverNames, server) {
		return "", "", false
	}
	return server, action, true
}

// Probe puts call through the gate as a proxy would: over the gate's
// socket, as the call Naming reads. A call of no proxied server is one
// of OpenCode's own tools, which a turn does not have.
func (h *Harness) Probe(ctx context.Context, call harness.ToolCall) (harness.Decision, error) {
	server, action, ok := h.serverTool(call.Name)
	if !ok {
		return harness.Decision{Reason: call.Name + " is not one of the tools this agent may use here: refused."}, nil
	}
	cwd := call.Cwd
	if cwd == "" {
		cwd = h.workDir
	}
	return mcpgate.AskWith(ctx, func(name string) string {
		for _, kv := range h.gate.Env() {
			if key, value, ok := strings.Cut(kv, "="); ok && key == name {
				return value
			}
		}
		return ""
	}, mcpgate.Request{Server: server, Action: action, Input: call.Input, Cwd: cwd, Conversation: call.Conversation, Held: call.Held})
}

// mcpServer is a server in OpenCode's configuration.
type mcpServer struct {
	Type     string   `json:"type"`
	Command  []string `json:"command"`
	CodeMode bool     `json:"codemode"`
}

// agent is an agent in OpenCode's configuration.
type agent struct {
	System string `json:"system"`
	Mode   string `json:"mode"`
}

// TurnConfig is OpenCode's configuration for a turn: every tool off but
// the MCP servers', each server behind its proxy, and the turn's
// instructions as an agent of its own. It goes to OpenCode in
// OPENCODE_CONFIG_CONTENT.
func (h *Harness) TurnConfig(turn harness.Turn) ([]byte, bool) {
	tools := map[string]bool{"*": false}
	servers := map[string]mcpServer{}
	addServer := func(name string, command []string) {
		servers[ServerPrefix+name] = mcpServer{Type: "local", Command: command}
		tools[ServerPrefix+name+"_*"] = true
	}
	shellOff := false
	addServer(h.host.Name, h.proxyCommand(h.host))
	for _, server := range h.servers {
		addServer(server.Name, h.proxyCommand(server))
	}
	for _, name := range turn.Disallowed {
		if name == h.naming.Name(ShellServer, mcpgate.ShellAction) {
			shellOff = true
		}
		if _, _, ok := h.serverTool(name); ok {
			tools[name] = false
		}
	}
	if !shellOff {
		addServer(ShellServer, append(append([]string(nil), h.self...), "mcp-shell", ShellServer))
	}
	config := map[string]any{
		"$schema":     "https://opencode.ai/config.json",
		"update":      "disable",
		"share":       "disabled",
		"websearch":   false,
		"automations": false,
		"snapshots":   false,
		"tools":       tools,
		"mcp":         map[string]any{"servers": servers},
	}
	system := turn.SystemPrompt
	if system == "" {
		system = h.instructions
	}
	if system != "" {
		config["agents"] = map[string]agent{agentName: {System: system, Mode: "primary"}}
	}
	data, _ := json.Marshal(config)
	return data, system != ""
}

// Args returns the command line of a turn after the program, continuing
// session when it is set. The prompt comes on standard input.
func (h *Harness) Args(turn harness.Turn, session string, withAgent bool) []string {
	args := []string{"run", "--format", "json", "--standalone"}
	if withAgent {
		args = append(args, "--agent", agentName)
	}
	if turn.Model != "" {
		args = append(args, "--model", turn.Model)
	}
	if session != "" {
		args = append(args, "--session", session)
	}
	return args
}

// proxyCommand is the command line of server's proxy.
func (h *Harness) proxyCommand(server harness.MCPServer) []string {
	command := append(append([]string(nil), h.self...), "mcp-proxy", server.Name, "--")
	return append(command, server.Command...)
}

// proxyEnv is what the proxies need from OpenCode's environment, which
// they inherit: the gate's address, the work folder, the host's
// variables and the turn's.
func (h *Harness) proxyEnv(turn harness.Turn) []string {
	env := append(h.gate.Env(), mcpgate.CwdEnv+"="+h.workDir)
	env = append(env, h.env...)
	return append(env, turn.Env...)
}

// without is env without the variables named.
func without(env []string, names ...string) []string {
	var kept []string
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(names, name) {
			kept = append(kept, kv)
		}
	}
	return kept
}

// Run runs one turn with `opencode run`, continuing the host's session
// unless the turn is fresh.
func (h *Harness) Run(ctx context.Context, turn harness.Turn) (harness.Result, error) {
	h.turns.Lock()
	defer h.turns.Unlock()
	program, found := findProgram(h.program, h.installer.folder())
	if !found {
		return harness.Result{}, errors.New("OpenCode isn't installed")
	}
	session := ""
	if !turn.Fresh {
		session, _ = h.session()
	}
	if err := os.MkdirAll(h.data, 0o700); err != nil {
		return harness.Result{}, err
	}
	config, withAgent := h.TurnConfig(turn)
	ctx, cancel := context.WithTimeout(ctx, h.turnLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, h.Args(turn, session, withAgent)...)
	cmd.Dir = h.workDir
	cmd.Env = append(h.agentEnv(), "OPENCODE_CONFIG_CONTENT="+string(config))
	cmd.Env = append(cmd.Env, h.proxyEnv(turn)...)
	cmd.Stdin = strings.NewReader(turn.Prompt)
	cmd.Stderr = os.Stderr
	ownGroup(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return harness.Result{}, err
	}
	if err := cmd.Start(); err != nil {
		return harness.Result{}, fmt.Errorf("starting OpenCode: %w", err)
	}
	result, started, failure, own := readEvents(stdout, turn.OnAnswer, h.serverTool, func() { _ = killGroup(cmd) })
	waitErr := cmd.Wait()
	if !turn.Fresh && started != "" && started != session {
		if err := os.MkdirAll(h.home, 0o700); err == nil {
			_ = os.WriteFile(filepath.Join(h.home, sessionFile), []byte(started+"\n"), 0o600)
		}
	}
	if own != "" {
		return result, fmt.Errorf("OpenCode ran a tool of its own (%s), which this harness turns off: the turn was stopped", own)
	}
	if len(result.Answers) == 0 {
		switch {
		case failure != "":
			return result, fmt.Errorf("OpenCode: %s", failure)
		case ctx.Err() != nil:
			return result, fmt.Errorf("OpenCode gave no answer: %w", ctx.Err())
		case waitErr != nil:
			return result, fmt.Errorf("OpenCode gave no answer: %w", waitErr)
		}
		return result, errors.New("OpenCode gave no answer")
	}
	if failure != "" {
		result.IsError = true
	}
	return result, nil
}

// event is one line of `opencode run --format json`.
type event struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionID"`
	Error     *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
	Part *part `json:"part"`
}

// part is an event's part: an answer, a tool call or a step's end.
type part struct {
	Text  string `json:"text"`
	Tool  string `json:"tool"`
	State *struct {
		Status string          `json:"status"`
		Input  json.RawMessage `json:"input"`
		Output json.RawMessage `json:"output"`
		Error  string          `json:"error"`
	} `json:"state"`
	Tokens *struct {
		Input  int `json:"input"`
		Output int `json:"output"`
		Cache  struct {
			Read  int `json:"read"`
			Write int `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
}

// maxLine is the longest line of OpenCode's output read.
const maxLine = 64 * 1024 * 1024

// readEvents reads a turn's events: its answers and tool calls, the
// session it ran in, and its failure, if it failed. A tool of OpenCode's
// own that ran, which a turn never has, stops the turn (stop) and is
// returned as own.
func readEvents(r io.Reader, onAnswer func(harness.Answer), serverTool func(string) (string, string, bool), stop func()) (result harness.Result, session string, failure string, own string) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), maxLine)
	for scanner.Scan() {
		var e event
		if json.Unmarshal(scanner.Bytes(), &e) != nil {
			continue
		}
		if session == "" && e.SessionID != "" {
			session = e.SessionID
			result.SessionID = session
		}
		switch e.Type {
		case "error":
			if e.Error != nil && e.Error.Message != "" {
				failure = e.Error.Message
			} else {
				failure = "the turn failed"
			}
		case "text":
			if e.Part == nil || strings.TrimSpace(e.Part.Text) == "" {
				continue
			}
			answer := harness.Answer{Text: e.Part.Text, Answered: []string{harness.PromptID}}
			result.Answers = append(result.Answers, answer)
			result.Text = answer.Text
			if onAnswer != nil {
				onAnswer(answer)
			}
		case "step_finish":
			if e.Part != nil && e.Part.Tokens != nil {
				t := e.Part.Tokens
				result.Usage.Add(harness.Usage{
					InputTokens:              t.Input,
					CacheReadInputTokens:     t.Cache.Read,
					CacheCreationInputTokens: t.Cache.Write,
					OutputTokens:             t.Output,
				})
			}
		case "tool_use":
			if e.Part == nil || e.Part.State == nil {
				continue
			}
			state := e.Part.State
			call := harness.Call{Tool: e.Part.Tool, Input: state.Input}
			switch state.Status {
			case "completed":
				var text string
				if json.Unmarshal(state.Output, &text) != nil {
					text = string(state.Output)
				}
				call.Output = text
			case "error":
				call.Output, call.IsError = state.Error, true
			default:
				continue
			}
			result.Calls = append(result.Calls, call)
			if _, _, ok := serverTool(e.Part.Tool); !ok && !call.IsError && own == "" {
				own = e.Part.Tool
				stop()
			}
		}
	}
	return result, session, failure, own
}
