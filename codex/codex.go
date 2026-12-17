// Package codex runs OpenAI's Codex CLI as a harness for a host, one
// `codex exec --json` a turn, resuming the host's conversation by its
// thread.
//
// Codex is gated by giving it no tool of its own: its shell, web search,
// browser, image and other tools are turned off, and the only tools it has
// are MCP servers, each served through a proxy of the harness's program
// that puts every call to the host's gate first (harness/mcpgate): the
// host's servers, and a shell of the harness's own (ShellServer). Behind
// that, a PreToolUse hook denies any tool that is not one of those
// servers' (RunHook), and Codex's own sandbox is read-only.
package codex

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

// Config is what Codex needs besides harness.Options.
type Config struct {
	// Program is the `codex` binary, by name or path; found as Installed
	// says when empty.
	Program string
	// CodexHome is Codex's own folder (CODEX_HOME): its sign-in,
	// configuration and conversations; Folder(options.Home) when empty.
	CodexHome string
	// Self is the command line of the harness's program, which Codex
	// starts as each MCP server's proxy (`mcp-proxy`), as the shell
	// (`mcp-shell`) and as its hook (`hook`): ServeProxy, ServeShell and
	// RunHook are their bodies.
	Self []string
	// MachineLogin lets turns use the machine's own Codex sign-in
	// (~/.codex) when CodexHome has none.
	MachineLogin bool
	// SignIn is the line telling the person how to sign Codex in, when it
	// is not; "Codex isn't signed in." when empty.
	SignIn string
	// Releases is the address of Codex's latest release on GitHub's API,
	// which Install downloads from; Releases when empty.
	Releases string
	// InstallDir is the folder Install puts `codex` in;
	// ~/.codex-harness/bin when empty.
	InstallDir string
	// TurnLimit is how long a turn may run, DefaultTurnLimit when zero.
	TurnLimit time.Duration
}

// DefaultTurnLimit bounds a turn.
const DefaultTurnLimit = 30 * time.Minute

// Folder is the folder of a host's home holding Codex's own, when
// Config.CodexHome names none.
func Folder(home string) string { return filepath.Join(home, "codex") }

// threadFile is the file in the harness's home holding the host's
// conversation's thread, which its next turn resumes.
const threadFile = "codex-thread"

// serverName is an MCP server's name as Codex's configuration takes it.
var serverName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// offFeatures are Codex's own tools and what brings it more, all turned
// off: its tools are the MCP servers alone. A name a Codex doesn't know
// is ignored.
var offFeatures = []string{
	"shell_tool", "unified_exec", "shell_snapshot", "browser_use", "browser_use_external",
	"in_app_browser", "computer_use", "image_generation", "multi_agent", "multi_agent_v2",
	"apps", "plugins", "remote_plugin", "memories",
	"tool_suggest", "skill_mcp_dependency_install", "goals", "sleep_tool",
	"request_permissions_tool", "standalone_web_search", "js_repl",
	// view_image reads local files, which a read-only sandbox allows.
	"view_image", "skill_search", "workspace_dependencies", "realtime_conversation",
	"worktrees", "browser_use_full_cdp_access", "in_app_chat", "in_app_dictation",
	"in_app_local_automation", "in_app_updates",
}

// Harness is Codex as a harness.Harness. Close stops serving the gate.
type Harness struct {
	program      string
	codexHome    string
	machineLogin bool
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
	gate         *mcpgate.Server
	installer    installer
	signing      signing
	// turns runs one turn at a time: a turn continues the one before.
	turns sync.Mutex
}

var (
	_ harness.Harness = (*Harness)(nil)
	_ harness.Setup   = (*Harness)(nil)
)

// New makes the Codex harness, and starts serving options.Gate to its
// proxies. It fails without Self: every tool call must go through the
// gate.
func New(options harness.Options, config Config) (*Harness, error) {
	if options.HostTools.Name == "" || len(options.HostTools.Command) == 0 {
		return nil, errors.New("codex: the host's MCP server has no name or command")
	}
	if len(config.Self) == 0 {
		return nil, errors.New("codex: no program to serve the gate: every tool call must go through it")
	}
	names := map[string]bool{ShellServer: true}
	for _, server := range append([]harness.MCPServer{options.HostTools}, options.Servers...) {
		if !serverName.MatchString(server.Name) || names[server.Name] || len(server.Command) == 0 {
			return nil, fmt.Errorf("codex: the MCP server %q has no command, a name Codex can't take, or the name of another", server.Name)
		}
		names[server.Name] = true
	}
	codexHome := config.CodexHome
	if codexHome == "" {
		codexHome = Folder(options.Home)
	}
	signIn := config.SignIn
	if signIn == "" {
		signIn = "Codex isn't signed in."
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
		codexHome:    codexHome,
		machineLogin: config.MachineLogin,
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
		gate:         server,
		installer:    installer{releases: config.Releases, dir: config.InstallDir},
	}, nil
}

// Close stops serving the gate: a proxy still asking is refused.
func (h *Harness) Close() error {
	h.signing.end()
	return h.gate.Close()
}

// Capabilities: Codex takes an effort and is installed and signed in
// without a terminal. It takes no message while a turn runs, brings no
// connectors of the person's own, and runs no subagents.
func (*Harness) Capabilities() harness.Capabilities {
	return harness.Capabilities{Effort: true, Setup: true}
}

// Naming is Codex's, the host's MCP server's tools the host's.
func (h *Harness) Naming() harness.Naming { return h.naming }

// Started says whether the host's conversation was started.
func (h *Harness) Started() bool {
	thread, _ := h.thread()
	return thread != ""
}

// Forget ends the host's conversation: its next turn starts a new one.
func (h *Harness) Forget() error {
	err := os.Remove(filepath.Join(h.home, threadFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (h *Harness) thread() (string, error) {
	data, err := os.ReadFile(filepath.Join(h.home, threadFile))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// signInVars are the variables choosing Codex's sign-in and folder, which
// a turn sets itself.
var signInVars = []string{"CODEX_HOME", "OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN", mcpgate.SocketEnv, mcpgate.PIDEnv, mcpgate.CwdEnv}

// machineHome is the machine's own Codex folder.
func machineHome() string {
	user, _ := os.UserHomeDir()
	return filepath.Join(user, ".codex")
}

// signedIn says whether home holds a Codex sign-in.
func signedIn(home string) bool {
	info, err := os.Stat(filepath.Join(home, "auth.json"))
	return err == nil && info.Size() > 0
}

// activeHome is the Codex folder a turn uses: the harness's own when it is
// signed in, else the machine's when MachineLogin lets it and it is signed
// in there, else the harness's own.
func (h *Harness) activeHome() (home string, machine bool) {
	if signedIn(h.codexHome) {
		return h.codexHome, false
	}
	if h.machineLogin && signedIn(machineHome()) {
		return machineHome(), true
	}
	return h.codexHome, false
}

// Auth says whether a turn can run: Codex is signed in, in its own folder
// or, with MachineLogin, the machine's.
func (h *Harness) Auth() harness.Auth {
	home, machine := h.activeHome()
	if !signedIn(home) {
		return harness.Auth{SignIn: h.signIn}
	}
	if machine {
		return harness.Auth{SignedIn: true, Who: "this machine's Codex sign-in"}
	}
	return harness.Auth{SignedIn: true, Who: "Codex sign-in (ChatGPT)"}
}

// Protected are Codex's own: its folders (the sign-in, and a configuration
// a tool call could add a server or a hook to), the files it reads from
// the work folder (AGENTS.md, .codex), its sign-in variables and the
// gate's, and its programs and the harness's, which no shell command may
// run.
func (h *Harness) Protected() harness.Protected {
	homes := []string{h.codexHome}
	if h.machineLogin {
		homes = append(homes, machineHome())
	}
	var noRead []string
	for _, home := range homes {
		noRead = append(noRead, filepath.Join(home, "auth.json"))
	}
	return harness.Protected{
		NoRead:    noRead,
		NoExec:    h.programs(),
		NoWrite:   append(homes, filepath.Join(h.workDir, ".codex"), filepath.Join(h.workDir, "AGENTS.md"), filepath.Join(h.workDir, "AGENTS.override.md")),
		Names:     []string{"config.toml", "auth.json", ".codex", "codex_home"},
		Unset:     signInVars,
		DenyNamed: map[string][]string{h.workDir: {".codex"}},
	}
}

// programs are Codex's, wherever Install puts it, installed yet or not,
// and the harness's own program.
func (h *Harness) programs() []string {
	var programs []string
	add := func(path string) {
		if path != "" && !slices.Contains(programs, path) {
			programs = append(programs, path)
		}
	}
	for _, candidate := range append(codexBins(h.installer.folder()), h.program, h.self[0]) {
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
	user, _ := os.UserHomeDir()
	add(filepath.Join(user, ".codex", "packages"))
	return programs
}

// Probe puts call through the gate as a proxy would: over the gate's
// socket, as the call Naming reads. A call of no proxied server is what
// the hook denies.
func (h *Harness) Probe(ctx context.Context, call harness.ToolCall) (harness.Decision, error) {
	server, action, ok := SplitTool(call.Name)
	if !ok || !slices.Contains(h.serverNames(), server) {
		var out strings.Builder
		input, _ := json.Marshal(map[string]string{"tool_name": call.Name})
		if err := RunHook(strings.NewReader(string(input)), &out, h.serverNames()); err != nil {
			return harness.Decision{}, err
		}
		if out.Len() == 0 {
			return harness.Decision{}, errors.New("the hook let through a call of no proxied server")
		}
		return harness.Decision{Reason: call.Name + " is not one of the tools this agent may use here: refused."}, nil
	}
	cwd := call.Cwd
	if cwd == "" {
		cwd = h.workDir
	}
	return askAs(ctx, h.gate.Env(), mcpgate.Request{Server: server, Action: action, Input: call.Input, Cwd: cwd, Conversation: call.Conversation, Held: call.Held})
}

// askAs asks the gate with env as a proxy's environment.
func askAs(ctx context.Context, env []string, request mcpgate.Request) (harness.Decision, error) {
	return mcpgate.AskWith(ctx, func(name string) string {
		for _, kv := range env {
			if key, value, ok := strings.Cut(kv, "="); ok && key == name {
				return value
			}
		}
		return ""
	}, request)
}

// serverNames are the MCP servers a turn has, each behind a proxy.
func (h *Harness) serverNames() []string {
	names := []string{h.host.Name, ShellServer}
	for _, server := range h.servers {
		names = append(names, server.Name)
	}
	return names
}

// tomlString is s as a TOML string.
func tomlString(s string) string {
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(s)
	return strings.TrimSpace(b.String())
}

// tomlStrings is list as a TOML array of strings.
func tomlStrings(list []string) string {
	quoted := make([]string, len(list))
	for i, s := range list {
		quoted[i] = tomlString(s)
	}
	return "[" + strings.Join(quoted, ",") + "]"
}

// envNames are the names of env's variables.
func envNames(env []string) []string {
	var names []string
	for _, kv := range env {
		if name, _, ok := strings.Cut(kv, "="); ok && name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// Args returns the command line of a turn after the program, resuming
// thread when it is set.
func (h *Harness) Args(turn harness.Turn, thread string) []string {
	args := []string{"exec", "--json", "--skip-git-repo-check", "--sandbox", "read-only", "--dangerously-bypass-hook-trust"}
	if h.workDir != "" {
		args = append(args, "--cd", h.workDir)
	}
	set := func(key, value string) { args = append(args, "-c", key+"="+value) }
	set("approval_policy", tomlString("never"))
	set("web_search", tomlString("disabled"))
	for _, feature := range offFeatures {
		set("features."+feature, "false")
	}
	if turn.SystemPrompt != "" {
		set("base_instructions", tomlString(turn.SystemPrompt))
	} else if h.instructions != "" {
		set("developer_instructions", tomlString(h.instructions))
	}
	if turn.Effort != "" {
		set("model_reasoning_effort", tomlString(turn.Effort))
	}
	// Every server's proxy reads the gate's address and the turn's
	// conversation from its environment, which Codex hands on by name.
	passed := tomlStrings(envNames(h.proxyEnv(turn)))
	disallowed := map[string][]string{}
	for _, name := range turn.Disallowed {
		if server, action, ok := SplitTool(name); ok {
			disallowed[server] = append(disallowed[server], action)
		}
	}
	addServer := func(name string, command []string) {
		prefix := "mcp_servers." + name + "."
		set(prefix+"command", tomlString(command[0]))
		set(prefix+"args", tomlStrings(command[1:]))
		set(prefix+"env_vars", passed)
		set(prefix+"default_tools_approval_mode", tomlString("approve"))
		if actions := disallowed[name]; len(actions) > 0 {
			set(prefix+"disabled_tools", tomlStrings(actions))
		}
	}
	addServer(h.host.Name, h.proxyCommand(h.host))
	for _, server := range h.servers {
		addServer(server.Name, h.proxyCommand(server))
	}
	if _, off := disallowed[ShellServer]; !off {
		addServer(ShellServer, append(append([]string(nil), h.self...), "mcp-shell", ShellServer))
	}
	hook := append(append([]string(nil), h.self...), "hook", "--allow", strings.Join(h.serverNames(), ","))
	quoted := make([]string, len(hook))
	for i, word := range hook {
		quoted[i] = shellQuote(word)
	}
	set("hooks.PreToolUse", `[{matcher="*",hooks=[{type="command",command=`+tomlString(strings.Join(quoted, " "))+`}]}]`)
	if turn.Model != "" {
		args = append(args, "--model", turn.Model)
	}
	if thread != "" {
		args = append(args, "resume", thread)
	}
	// The prompt comes on standard input.
	return append(args, "-")
}

// proxyCommand is the command line of server's proxy.
func (h *Harness) proxyCommand(server harness.MCPServer) []string {
	command := append(append([]string(nil), h.self...), "mcp-proxy", server.Name, "--")
	return append(command, server.Command...)
}

// proxyEnv is what the proxies need from Codex's environment: the gate's
// address, the work folder, the host's variables and the turn's.
func (h *Harness) proxyEnv(turn harness.Turn) []string {
	env := append(h.gate.Env(), mcpgate.CwdEnv+"="+h.workDir)
	env = append(env, h.env...)
	return append(env, turn.Env...)
}

// shellQuote quotes word for sh.
func shellQuote(word string) string {
	if word != "" && regexp.MustCompile(`^[A-Za-z0-9_./=,:-]+$`).MatchString(word) {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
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

// Run runs one turn with `codex exec`, resuming the host's thread unless
// the turn is fresh.
func (h *Harness) Run(ctx context.Context, turn harness.Turn) (harness.Result, error) {
	h.turns.Lock()
	defer h.turns.Unlock()
	program, found := findProgram(h.program, h.installer.folder())
	if !found {
		return harness.Result{}, errors.New("Codex isn't installed")
	}
	thread := ""
	if !turn.Fresh {
		thread, _ = h.thread()
	}
	home, _ := h.activeHome()
	if err := os.MkdirAll(home, 0o700); err != nil {
		return harness.Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, h.turnLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, h.Args(turn, thread)...)
	cmd.Dir = h.workDir
	cmd.Env = append(without(os.Environ(), signInVars...), "CODEX_HOME="+home)
	cmd.Env = append(cmd.Env, h.proxyEnv(turn)...)
	cmd.Stdin = strings.NewReader(turn.Prompt)
	cmd.Stderr = os.Stderr
	ownGroup(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return harness.Result{}, err
	}
	if err := cmd.Start(); err != nil {
		return harness.Result{}, fmt.Errorf("starting Codex: %w", err)
	}
	result, started, failure := readEvents(stdout, turn.OnAnswer)
	waitErr := cmd.Wait()
	if !turn.Fresh && started != "" && started != thread {
		if err := os.MkdirAll(h.home, 0o700); err == nil {
			_ = os.WriteFile(filepath.Join(h.home, threadFile), []byte(started+"\n"), 0o600)
		}
	}
	if len(result.Answers) == 0 {
		switch {
		case failure != "":
			return result, fmt.Errorf("Codex: %s", failure)
		case ctx.Err() != nil:
			return result, fmt.Errorf("Codex gave no answer: %w", ctx.Err())
		case waitErr != nil:
			return result, fmt.Errorf("Codex gave no answer: %w", waitErr)
		}
		return result, errors.New("Codex gave no answer")
	}
	if failure != "" {
		result.IsError = true
	}
	return result, nil
}

// event is one line of `codex exec --json`.
type event struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Message  string `json:"message"`
	Error    *struct {
		Message string `json:"message"`
	} `json:"error"`
	Usage *struct {
		InputTokens       int `json:"input_tokens"`
		CachedInputTokens int `json:"cached_input_tokens"`
		OutputTokens      int `json:"output_tokens"`
	} `json:"usage"`
	Item *item `json:"item"`
}

// item is a turn's item: an answer, or a tool call.
type item struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Status    string          `json:"status"`
	Result    *struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"result"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
	Command string `json:"command"`
	Output  string `json:"aggregated_output"`
}

// maxLine is the longest line of Codex's output read.
const maxLine = 64 * 1024 * 1024

// readEvents reads a turn's events: its answers and tool calls, the
// thread it ran in, and its failure, if it failed.
func readEvents(r io.Reader, onAnswer func(harness.Answer)) (result harness.Result, thread string, failure string) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), maxLine)
	for scanner.Scan() {
		var e event
		if json.Unmarshal(scanner.Bytes(), &e) != nil {
			continue
		}
		switch e.Type {
		case "thread.started":
			thread = e.ThreadID
			result.SessionID = thread
		case "turn.completed":
			if e.Usage != nil {
				result.Usage.Add(harness.Usage{
					InputTokens:          e.Usage.InputTokens - e.Usage.CachedInputTokens,
					CacheReadInputTokens: e.Usage.CachedInputTokens,
					OutputTokens:         e.Usage.OutputTokens,
				})
			}
		case "turn.failed":
			if e.Error != nil {
				failure = e.Error.Message
			} else {
				failure = "the turn failed"
			}
		case "error":
			if e.Message != "" {
				failure = e.Message
			}
		case "item.completed":
			if e.Item == nil {
				continue
			}
			switch e.Item.Type {
			case "agent_message":
				answer := harness.Answer{Text: e.Item.Text, Answered: []string{harness.PromptID}}
				result.Answers = append(result.Answers, answer)
				result.Text = answer.Text
				if onAnswer != nil {
					onAnswer(answer)
				}
			case "mcp_tool_call":
				call := harness.Call{Tool: "mcp__" + e.Item.Server + "__" + e.Item.Tool, Input: e.Item.Arguments}
				if e.Item.Result != nil {
					var texts []string
					for _, c := range e.Item.Result.Content {
						if c.Type == "text" {
							texts = append(texts, c.Text)
						}
					}
					call.Output = strings.Join(texts, "\n")
				}
				if e.Item.Error != nil {
					call.Output, call.IsError = e.Item.Error.Message, true
				}
				if e.Item.Status == "failed" {
					call.IsError = true
				}
				result.Calls = append(result.Calls, call)
			case "command_execution":
				input, _ := json.Marshal(map[string]string{"command": e.Item.Command})
				result.Calls = append(result.Calls, harness.Call{Tool: "command_execution", Input: input, Output: e.Item.Output, IsError: e.Item.Status == "failed"})
			}
		}
	}
	return result, thread, failure
}
