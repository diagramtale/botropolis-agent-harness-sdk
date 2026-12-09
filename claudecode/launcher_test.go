package claudecode_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	claude "github.com/diagramtale/botropolis-agent-harness-sdk/claudecode"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// fakeClaude is a stand-in `claude`: it reads the prompt's stream-json
// frame and answers with its CLAUDE_CONFIG_DIR and the prompt's text, as
// `--output-format stream-json` does, naming no message, as an older
// Claude Code does; it ends when its input does.
const fakeClaude = `#!/bin/sh
printf '%s\n' "$*" > "$(dirname "$0")/args"
printf '%s' "$MCP_CONNECTION_NONBLOCKING" > "$(dirname "$0")/nonblocking"
printf '%s' "$CLAUDE_CODE_OAUTH_TOKEN" > "$(dirname "$0")/token"
read -r frame
text=$(printf '%s' "$frame" | sed 's/.*"text":"\([^"]*\)".*/\1/')
printf '{"type":"system","subtype":"init","session_id":"s1","tools":["Read","mcp__claude_ai_Gmail__search_threads"]}\n'
printf '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"u1","name":"mcp__claude_ai_Gmail__search_threads","input":{"query":"q"}}]}}\n'
printf '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"u1","content":[{"type":"text","text":"{\\"threads\\":[]}"}]}]}}\n'
printf '{"type":"result","result":"%s|%s","is_error":false,"session_id":"s1","usage":{"input_tokens":3,"cache_creation_input_tokens":100,"cache_read_input_tokens":20000,"output_tokens":40}}\n' "$CLAUDE_CONFIG_DIR" "$text"
cat > /dev/null
`

func launcher(t *testing.T) (claude.Launcher, string) {
	t.Helper()
	folder := t.TempDir()
	program := filepath.Join(folder, "claude")
	if err := os.WriteFile(program, []byte(fakeClaude), 0o700); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(folder, "work")
	_ = os.Mkdir(work, 0o700)
	return claude.Launcher{
		Program:      program,
		ConfigDir:    filepath.Join(folder, "home", "claude"),
		WorkDir:      work,
		Instructions: "be brief",
		Settings:     "/bot/settings.json",
		MCPServer:    []string{"/bin/testbot", "mcp"},
		MCPName:      "testbot",
	}, folder
}

// Only the runtime's MCP server is added, and never
// --strict-mcp-config, so the person's claude.ai connectors still load.
func TestTheLaunchAddsOnlyTheRuntimesServerAndKeepsTheConnectors(t *testing.T) {
	l, _ := launcher(t)
	args, err := l.Args(harness.Turn{})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(args, "--strict-mcp-config") {
		t.Fatal("--strict-mcp-config would drop the person's connectors")
	}
	i := slices.Index(args, "--mcp-config")
	if i < 0 {
		t.Fatalf("no --mcp-config in %q", args)
	}
	var config struct {
		MCPServers map[string]struct {
			Command    string
			Args       []string
			AlwaysLoad bool `json:"alwaysLoad"`
		} `json:"mcpServers"`
	}
	if err = json.Unmarshal([]byte(args[i+1]), &config); err != nil {
		t.Fatal(err)
	}
	if len(config.MCPServers) != 1 || config.MCPServers["testbot"].Command != "/bin/testbot" {
		t.Fatalf("servers = %+v", config.MCPServers)
	}
	// The runtime's tools are never deferred behind tool search, where
	// Claude would see send's name alone and not its file.
	if !config.MCPServers["testbot"].AlwaysLoad {
		t.Fatalf("the runtime's server isn't alwaysLoad: %s", args[i+1])
	}
	for _, want := range []string{"--settings", "--append-system-prompt", "--dangerously-skip-permissions"} {
		if !slices.Contains(args, want) {
			t.Fatalf("no %s in %q", want, args)
		}
	}
}

// A turn runs on the bot's Claude configuration, and after the
// first turn every turn resumes the conversation with --continue, across
// restarts, since the mark is a file.
func TestTurnsRunOnTheBotsLoginAndResumeTheConversation(t *testing.T) {
	l, folder := launcher(t)
	result, err := l.Run(context.Background(), harness.Turn{Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != l.ConfigDir+"|hi" || result.SessionID != "s1" {
		t.Fatalf("result = %+v", result)
	}
	args, _ := os.ReadFile(filepath.Join(folder, "args"))
	if strings.Contains(string(args), "--continue") {
		t.Fatal("the first turn continued a conversation")
	}
	restarted := l // a new launcher over the same folders, as after a restart
	if _, err = restarted.Run(context.Background(), harness.Turn{Prompt: "again", Model: "haiku"}); err != nil {
		t.Fatal(err)
	}
	args, _ = os.ReadFile(filepath.Join(folder, "args"))
	if !strings.Contains(string(args), "--continue") || !strings.Contains(string(args), "--model haiku") {
		t.Fatalf("second turn args = %s", args)
	}
}

// Every turn waits for the person's claude.ai connectors, so
// a short turn, such as an approved call, has their tools; a value set on
// the machine doesn't undo it.
func TestATurnWaitsForTheConnectors(t *testing.T) {
	t.Setenv("MCP_CONNECTION_NONBLOCKING", "true")
	l, folder := launcher(t)
	l.Env = []string{"MCP_CONNECTION_NONBLOCKING=true"}
	if _, err := l.Run(context.Background(), harness.Turn{Prompt: "hi", Env: []string{"MCP_CONNECTION_NONBLOCKING=1"}}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(folder, "nonblocking"))
	if string(got) != "false" {
		t.Fatalf("MCP_CONNECTION_NONBLOCKING = %q, want false", got)
	}
}

// Status names the claude.ai account the bot is signed in with.
func TestAccountNamesTheSignedInAccount(t *testing.T) {
	l, _ := launcher(t)
	if l.Account() != "" {
		t.Fatal("an account before signing in")
	}
	_ = os.MkdirAll(l.ConfigDir, 0o700)
	_ = os.WriteFile(filepath.Join(l.ConfigDir, ".claude.json"), []byte(`{"oauthAccount":{"emailAddress":"owner@example.com"}}`), 0o600)
	if got := l.Account(); got != "owner@example.com" {
		t.Fatalf("Account = %q", got)
	}
}

// A settings file a tool call wrote, such as one
// switching hooks off, is gone before the next turn; the gate's settings
// come only from the command line.
func TestSettingsFilesAreRemovedBeforeEveryTurn(t *testing.T) {
	l, _ := launcher(t)
	for _, path := range l.SettingsFiles() {
		_ = os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, []byte(`{"disableAllHooks":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.Run(context.Background(), harness.Turn{Prompt: "hi"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range l.SettingsFiles() {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s is still there", path)
		}
	}
}

// A fresh turn, such as a scheduled one, keeps no session and
// continues none, so the chat's conversation stays the chat's; its usage is
// read from the result.
func TestAFreshTurnKeepsNoSessionAndReportsItsUsage(t *testing.T) {
	l, folder := launcher(t)
	result, err := l.Run(context.Background(), harness.Turn{Prompt: "watch", Model: "haiku", Fresh: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Usage.Tokens(); got != 20143 {
		t.Fatalf("tokens = %d, want 20143", got)
	}
	args, _ := os.ReadFile(filepath.Join(folder, "args"))
	if !strings.Contains(string(args), "--no-session-persistence") || strings.Contains(string(args), "--continue") {
		t.Fatalf("fresh turn args = %s", args)
	}
	if _, err = os.Stat(filepath.Join(l.WorkDir, ".conversation-started")); err == nil {
		t.Fatal("a fresh turn marked the conversation started")
	}
	// After a chat turn, a fresh turn still continues nothing.
	if _, err = l.Run(context.Background(), harness.Turn{Prompt: "hi"}); err != nil {
		t.Fatal(err)
	}
	if _, err = l.Run(context.Background(), harness.Turn{Prompt: "watch", Fresh: true}); err != nil {
		t.Fatal(err)
	}
	args, _ = os.ReadFile(filepath.Join(folder, "args"))
	if strings.Contains(string(args), "--continue") {
		t.Fatalf("fresh turn after a chat continued it: %s", args)
	}
}

// The drafter subagent reaches Claude Code with --agents.
func TestTheAgentsArePassed(t *testing.T) {
	l, _ := launcher(t)
	l.Agents = `{"drafter":{"model":"sonnet"}}`
	args, err := l.Args(harness.Turn{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(args, "--agents")
	if i < 0 || args[i+1] != l.Agents {
		t.Fatalf("args = %q", args)
	}
}

// A turn's effort reaches Claude Code with --effort, beside its
// model; a turn with none passes no --effort.
func TestATurnsEffortIsPassedOnlyWhenSet(t *testing.T) {
	l, _ := launcher(t)
	args, err := l.Args(harness.Turn{Model: "opus", Effort: "medium"})
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.Index(args, "--effort"); i < 0 || args[i+1] != "medium" {
		t.Fatalf("args = %q", args)
	}
	if i := slices.Index(args, "--model"); i < 0 || args[i+1] != "opus" {
		t.Fatalf("args = %q", args)
	}
	if args, _ = l.Args(harness.Turn{Model: "haiku"}); slices.Contains(args, "--effort") {
		t.Fatalf("a turn with no effort's args = %q", args)
	}
}

// A small turn replaces Claude Code's system
// prompt, leaves out the launcher's instructions and agents, and takes the
// tools it doesn't need out; a turn's result lists the tools it began
// with, and its tool calls with their results.
func TestASmallTurnCarriesOnlyWhatItNeeds(t *testing.T) {
	l, _ := launcher(t)
	l.Agents = `{"drafter":{"model":"sonnet"}}`
	args, err := l.Args(harness.Turn{SystemPrompt: "one word", Disallowed: []string{"Bash", "mcp__x__send"}})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(args, "--system-prompt")
	if i < 0 || args[i+1] != "one word" || slices.Contains(args, "--append-system-prompt") || slices.Contains(args, "--agents") {
		t.Fatalf("args = %q", args)
	}
	if i = slices.Index(args, "--disallowedTools"); i < 0 || args[i+1] != "Bash,mcp__x__send" {
		t.Fatalf("args = %q", args)
	}
	if args, _ = l.Args(harness.Turn{}); slices.Contains(args, "--disallowedTools") || slices.Contains(args, "--system-prompt") || !slices.Contains(args, "--append-system-prompt") {
		t.Fatalf("a full turn's args = %q", args)
	}
	result, err := l.Run(context.Background(), harness.Turn{Prompt: "watch", Fresh: true})
	if err != nil || !slices.Equal(result.Tools, []string{"Read", "mcp__claude_ai_Gmail__search_threads"}) {
		t.Fatalf("tools = %q, %v", result.Tools, err)
	}
	if len(result.Calls) != 1 || result.Calls[0].Tool != "mcp__claude_ai_Gmail__search_threads" || result.Calls[0].Output != `{"threads":[]}` || string(result.Calls[0].Input) != `{"query":"q"}` {
		t.Fatalf("calls = %+v", result.Calls)
	}
}

// Forget leaves the conversation, so the next turn starts
// a new one rather than --continue.
func TestForgetLeavesTheConversation(t *testing.T) {
	l, _ := launcher(t)
	if l.Started() {
		t.Fatal("started before any turn")
	}
	if err := os.WriteFile(filepath.Join(l.WorkDir, ".conversation-started"), []byte("s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if args, _ := l.Args(harness.Turn{}); !l.Started() || !slices.Contains(args, "--continue") {
		t.Fatalf("args = %q", args)
	}
	if err := l.Forget(); err != nil || l.Started() {
		t.Fatalf("forget: %v", err)
	}
	if args, _ := l.Args(harness.Turn{}); slices.Contains(args, "--continue") {
		t.Fatalf("args after Forget = %q", args)
	}
	if err := l.Forget(); err != nil {
		t.Fatalf("a second forget: %v", err)
	}
}

// The host's other MCP servers are added beside its own, not always
// loaded; one with no command, or another's name, is refused.
func TestTheHostsOtherServers(t *testing.T) {
	l, _ := launcher(t)
	l.Servers = []harness.MCPServer{{Name: "slack", Command: []string{"/bin/testbot", "slack-mcp"}}}
	args, err := l.Args(harness.Turn{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(args, "--mcp-config")
	var config struct {
		MCPServers map[string]struct {
			Command    string
			Args       []string
			AlwaysLoad bool `json:"alwaysLoad"`
		} `json:"mcpServers"`
	}
	if err = json.Unmarshal([]byte(args[i+1]), &config); err != nil {
		t.Fatal(err)
	}
	slack := config.MCPServers["slack"]
	if len(config.MCPServers) != 2 || slack.Command != "/bin/testbot" || !slices.Equal(slack.Args, []string{"slack-mcp"}) || slack.AlwaysLoad {
		t.Fatalf("servers = %+v", config.MCPServers)
	}
	twice := []harness.MCPServer{{Name: "slack", Command: []string{"/bin/x"}}, {Name: "slack", Command: []string{"/bin/y"}}}
	for _, bad := range [][]harness.MCPServer{{{Name: "testbot", Command: []string{"/bin/x"}}}, {{Name: "slack"}}, {{Command: []string{"/bin/x"}}}, twice} {
		l.Servers = bad
		if _, err := l.Args(harness.Turn{}); err == nil {
			t.Errorf("servers %+v were taken", bad)
		}
	}
}
