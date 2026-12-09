// Package claudecode runs Claude Code as a harness for a host, one
// process a turn, resuming the host's conversation with --continue. A turn speaks stream-json, so a
// message arriving while it runs can be written into it (Steering).
//
// The person's claude.ai connectors load because the host's MCP server
// is added with --mcp-config and --strict-mcp-config is never passed.
package claudecode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// Launcher runs Claude Code turns for one host.
type Launcher struct {
	// Program is the `claude` binary, by name or path.
	Program string
	// ConfigDir is CLAUDE_CONFIG_DIR: the Claude login, conversations and
	// memory, signed in with the person's claude.ai account.
	ConfigDir string
	// WorkDir is the folder Claude Code runs in; --continue resumes the
	// latest conversation of this folder.
	WorkDir string
	// Instructions are appended to Claude Code's system prompt.
	Instructions string
	// Settings are the Claude settings holding the gate hook, as JSON given
	// on the command line, never a file a tool call could change.
	Settings string
	// MCPServer is the command line of the host's MCP server, and
	// MCPName its name, which Claude Code names its tools by.
	MCPServer []string
	MCPName   string
	// Servers are the host's other MCP servers, added beside it: their
	// tools are connectors.
	Servers []harness.MCPServer
	// Agents are the subagents Claude may hand work to, as Claude Code's
	// --agents JSON, such as a drafter on a stronger model; none when empty.
	Agents string
	// Env is added to Claude Code's environment, and so to its hooks' and
	// MCP servers'.
	Env []string
	// Token, when set, reads a long-lived Claude sign-in before each turn
	// (claudetoken): "" when there is none. A turn given one runs with
	// CLAUDE_CODE_OAUTH_TOKEN, ConfigDir still its configuration.
	Token func() (string, error)
	// PreferOwnLogin is set for a host using claude.ai connectors, which
	// the token may not bring: it uses its own login when it has one, and
	// the token only when it has none.
	PreferOwnLogin bool
	// AfterResult is how long a turn's input stays open, with no output,
	// after a result that left a message written unanswered; TurnLimit is
	// how long it stays open at most. Closing it ends the turn once Claude
	// Code has answered what it read. DefaultAfterResult and
	// DefaultTurnLimit when zero.
	AfterResult time.Duration
	TurnLimit   time.Duration
	// KillAfter is how long Claude Code may run on once TurnLimit closed
	// its input, as when a tool or model call hangs, before it is killed;
	// DefaultKillAfter when zero.
	KillAfter time.Duration
}

// maxLine is the longest line of Claude Code's output read.
var maxLine = 64 * 1024 * 1024

// The turn timeouts' defaults.
const (
	DefaultAfterResult = time.Minute
	DefaultTurnLimit   = 30 * time.Minute
	DefaultKillAfter   = 2 * time.Minute
)

// waitForConnectors makes Claude Code connect its MCP servers, the
// person's claude.ai connectors among them, before the turn's first
// message.
const waitForConnectors = "MCP_CONNECTION_NONBLOCKING=false"

// startedFile marks, in WorkDir, that a conversation was started, so later
// turns pass --continue.
const startedFile = ".conversation-started"

// Started says whether the host's conversation was started, so its next
// turn continues it.
func (l Launcher) Started() bool {
	_, err := os.Stat(filepath.Join(l.WorkDir, startedFile))
	return err == nil
}

// Forget leaves the host's conversation: its next turn starts a new one.
func (l Launcher) Forget() error {
	err := os.Remove(filepath.Join(l.WorkDir, startedFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Args returns the command line of a turn, after the program.
func (l Launcher) Args(turn harness.Turn) ([]string, error) {
	if l.MCPName == "" {
		return nil, errors.New("the host's MCP server has no name")
	}
	// alwaysLoad: the host's tools (such as sending a file or asking a
	// question) are always in the prompt, never deferred
	// behind Claude Code's tool search, where Claude sees their names alone
	// and not what they take (send's file among them).
	servers := map[string]any{l.MCPName: map[string]any{"command": l.MCPServer[0], "args": l.MCPServer[1:], "alwaysLoad": true}}
	for _, other := range l.Servers {
		if other.Name == "" || len(other.Command) == 0 || other.Name == l.MCPName || servers[other.Name] != nil {
			return nil, fmt.Errorf("the host's MCP server %q has no command, or the name of another", other.Name)
		}
		servers[other.Name] = map[string]any{"command": other.Command[0], "args": other.Command[1:]}
	}
	config, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		return nil, err
	}
	args := []string{
		"--print",
		"--output-format", "stream-json",
		"--verbose",
		"--input-format", "stream-json",
		// Each result names the user messages its turn answered, steered
		// ones among them.
		"--replay-user-messages",
		"--dangerously-skip-permissions",
		"--mcp-config", string(config),
	}
	if l.Settings != "" {
		args = append(args, "--settings", l.Settings)
	}
	if turn.SystemPrompt != "" {
		args = append(args, "--system-prompt", turn.SystemPrompt)
	} else {
		if l.Instructions != "" {
			args = append(args, "--append-system-prompt", l.Instructions)
		}
		if l.Agents != "" {
			args = append(args, "--agents", l.Agents)
		}
	}
	if len(turn.Disallowed) > 0 {
		args = append(args, "--disallowedTools", strings.Join(turn.Disallowed, ","))
	}
	if turn.Model != "" {
		args = append(args, "--model", turn.Model)
	}
	if turn.Effort != "" {
		args = append(args, "--effort", turn.Effort)
	}
	if turn.Fresh {
		return append(args, "--no-session-persistence"), nil
	}
	_, err = os.Stat(filepath.Join(l.WorkDir, startedFile))
	if err == nil {
		args = append(args, "--continue")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return args, nil
}

// SettingsFiles are the settings files Claude Code would read besides the
// command line's: removed before every turn, so none a tool call wrote
// (`"disableAllHooks": true`, say) counts.
func (l Launcher) SettingsFiles() []string {
	return []string{
		filepath.Join(l.ConfigDir, "settings.json"),
		filepath.Join(l.ConfigDir, "settings.local.json"),
		filepath.Join(l.WorkDir, ".claude", "settings.json"),
		filepath.Join(l.WorkDir, ".claude", "settings.local.json"),
	}
}

// Run runs one turn to its end and returns its answers. Its input closes,
// so Claude Code ends, once every message written is answered, at an
// error result, AfterResult after a result with nothing printed since,
// or at TurnLimit: a result that never names a message can't hold the
// turn open.
func (l Launcher) Run(ctx context.Context, turn harness.Turn) (harness.Result, error) {
	for _, path := range l.SettingsFiles() {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return harness.Result{}, fmt.Errorf("removing %s: %w", path, err)
		}
	}
	args, err := l.Args(turn)
	if err != nil {
		return harness.Result{}, err
	}
	// kill ends Claude Code: at TurnLimit and KillAfter, or when its
	// output can't be read, so Wait never blocks.
	ctx, kill := context.WithCancel(ctx)
	defer kill()
	command := exec.CommandContext(ctx, l.program(), args...)
	command.Dir = l.WorkDir
	command.Env = append(append(append(os.Environ(), "CLAUDE_CONFIG_DIR="+l.ConfigDir), l.Env...), turn.Env...)
	if token := l.token(); token != "" {
		command.Env = append(command.Env, tokenEnv+"="+token)
	}
	// Claude Code loads the claude.ai connectors in the background unless
	// told to wait: a short turn, such as an approved call, then runs
	// with none of their tools. Last, so
	// no other value wins.
	command.Env = append(command.Env, waitForConnectors)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	command.WaitDelay = 2 * time.Second // for a child left holding stderr
	stdin, err := command.StdinPipe()
	if err != nil {
		return harness.Result{}, err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return harness.Result{}, err
	}
	if err = command.Start(); err != nil {
		return harness.Result{}, err
	}
	steering := newStream(turn.Steering, stdin)
	defer steering.close()
	if err = steering.start(turn.Prompt); err != nil {
		steering.close()
		_ = command.Wait()
		return harness.Result{}, fmt.Errorf("claude: writing the prompt: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	afterResult, limit := l.AfterResult, l.TurnLimit
	if afterResult <= 0 {
		afterResult = DefaultAfterResult
	}
	if limit <= 0 {
		limit = DefaultTurnLimit
	}
	killAfter := l.KillAfter
	if killAfter <= 0 {
		killAfter = DefaultKillAfter
	}
	var killTimer *time.Timer
	var killMu sync.Mutex
	limitTimer := time.AfterFunc(limit, func() {
		steering.close()
		killMu.Lock()
		killTimer = time.AfterFunc(killAfter, func() {
			kill()
			// A child it left may still hold its output open: stop
			// reading, so the turn ends whatever it left running.
			_ = stdout.Close()
		})
		killMu.Unlock()
	})
	defer func() {
		limitTimer.Stop()
		killMu.Lock()
		if killTimer != nil {
			killTimer.Stop()
		}
		killMu.Unlock()
	}()
	// quiet closes the input once a result left a message unanswered and
	// nothing was printed for afterResult.
	quiet := time.AfterFunc(time.Hour, steering.close)
	quiet.Stop()
	defer quiet.Stop()

	var result harness.Result
	calls := callReader{}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, min(1024*1024, maxLine)), maxLine)
	waiting := false
	for scanner.Scan() {
		if waiting {
			quiet.Reset(afterResult)
		}
		var frame struct {
			Type             string        `json:"type"`
			Subtype          string        `json:"subtype"`
			Result           string        `json:"result"`
			IsError          bool          `json:"is_error"`
			SessionID        string        `json:"session_id"`
			Usage            harness.Usage `json:"usage"`
			UserMessageUUIDs *[]string     `json:"user_message_uuids"`
			Tools            []string      `json:"tools"`
			Message          struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(scanner.Bytes(), &frame) != nil {
			continue
		}
		if frame.Type == "system" && frame.Subtype == "init" {
			for _, tool := range frame.Tools {
				if !slices.Contains(result.Tools, tool) {
					result.Tools = append(result.Tools, tool)
				}
			}
		}
		if frame.Type == "assistant" || frame.Type == "user" {
			calls.read(frame.Type, frame.Message.Content, &result)
		}
		if frame.Type == "system" && frame.SessionID != "" {
			steering.setSession(frame.SessionID)
		}
		if frame.Type != "result" {
			continue
		}
		answer := harness.Answer{Text: frame.Result, IsError: frame.IsError, Answered: steering.names(frame.UserMessageUUIDs)}
		result.Answers = append(result.Answers, answer)
		result.Text, result.IsError = answer.Text, answer.IsError
		result.Usage.Add(frame.Usage)
		if frame.SessionID != "" {
			result.SessionID = frame.SessionID
		}
		if turn.OnAnswer != nil {
			turn.OnAnswer(answer)
		}
		switch {
		case answer.IsError, !steering.turn.Unanswered(result.Answers):
			// An error ends the turn, whatever it names.
			steering.close()
			waiting = false
			quiet.Stop()
		default:
			waiting = true
			quiet.Reset(afterResult)
		}
	}
	readErr := scanner.Err()
	if readErr != nil {
		// A read that failed, or a line past the buffer: Claude Code would
		// block writing the rest, so it is ended rather than waited on.
		kill()
	}
	steering.close()
	err = command.Wait()
	if readErr != nil {
		err = fmt.Errorf("reading its output: %w", readErr)
	}
	if len(result.Answers) == 0 {
		if err == nil {
			err = errors.New("it printed no result")
		}
		return harness.Result{}, fmt.Errorf("claude: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if result.SessionID != "" && !turn.Fresh {
		_ = os.WriteFile(filepath.Join(l.WorkDir, startedFile), []byte(result.SessionID+"\n"), 0o600)
	}
	result.IsError = result.IsError || err != nil
	return result, nil
}

// Account returns the email of the claude.ai account the launcher is
// signed in with, read from its configuration; empty when it is signed out.
func (l Launcher) Account() string {
	var config struct {
		OAuthAccount struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"oauthAccount"`
	}
	data, err := os.ReadFile(filepath.Join(l.ConfigDir, ".claude.json"))
	if err != nil || json.Unmarshal(data, &config) != nil {
		return ""
	}
	return config.OAuthAccount.EmailAddress
}

// tokenEnv is Claude Code's variable for a long-lived sign-in token.
const tokenEnv = "CLAUDE_CODE_OAUTH_TOKEN"

// token is the sign-in token when this turn is to use it: there is one,
// and the host doesn't prefer a login of the configuration's that it has.
func (l Launcher) token() string {
	if l.Token == nil || (l.PreferOwnLogin && l.Account() != "") {
		return ""
	}
	token, err := l.Token()
	if err != nil {
		log.Printf("claude sign-in: %v", err)
		return ""
	}
	return token
}

// SignedIn reports whether a turn has a sign-in: the token, or the
// configuration's login.
func (l Launcher) SignedIn() bool {
	return l.SignIn() != ""
}

// SignIn is the sign-in a turn uses now: SignInToken, the token;
// SignInLogin, the configuration's login; or "", none.
func (l Launcher) SignIn() string {
	if l.token() != "" {
		return SignInToken
	}
	if l.Account() != "" {
		return SignInLogin
	}
	return ""
}

// The sign-ins a turn may use (SignIn).
const (
	SignInToken = "token"
	SignInLogin = "login"
)

// Login runs Claude Code interactively in its configuration, for the
// person to sign in with /login.
func (l Launcher) Login(ctx context.Context) error {
	command := exec.CommandContext(ctx, l.program())
	command.Dir = l.WorkDir
	command.Env = append(os.Environ(), "CLAUDE_CONFIG_DIR="+l.ConfigDir)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	return command.Run()
}

// callReader pairs the tool calls of assistant messages with the results
// in the user messages after them.
type callReader map[string]harness.Call

func (c callReader) read(kind string, content json.RawMessage, result *harness.Result) {
	var blocks []struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		switch {
		case kind == "assistant" && b.Type == "tool_use":
			c[b.ID] = harness.Call{Tool: b.Name, Input: b.Input}
		case kind == "user" && b.Type == "tool_result":
			call, ok := c[b.ToolUseID]
			if !ok {
				continue
			}
			call.Output, call.IsError = text(b.Content), b.IsError
			result.Calls = append(result.Calls, call)
		}
	}
}

// text is a tool result's content as text: a string, or its text blocks
// joined.
func text(content json.RawMessage) string {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(content, &blocks)
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}
