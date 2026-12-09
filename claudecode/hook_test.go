package claudecode_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	claude "github.com/diagramtale/botropolis-agent-harness-sdk/claudecode"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// runHook runs the hook on one PreToolUse input with decide, and returns
// what it printed.
func runHook(t *testing.T, input string, decide func(context.Context, harness.ToolCall) (harness.Decision, error)) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := claude.Hook(claude.Naming{BotServer: "testbot"})(context.Background(), strings.NewReader(input), &out, decide)
	return out.String(), err
}

func deciding(d harness.Decision) func(context.Context, harness.ToolCall) (harness.Decision, error) {
	return func(context.Context, harness.ToolCall) (harness.Decision, error) { return d, nil }
}

// The hook prints, in Claude Code's format: nothing to let a call
// run, the command to run instead as its updatedInput, a deny with the
// reason; a call it cannot read is denied.
func TestTheHookPrintsClaudeCodesDecisions(t *testing.T) {
	const bash = `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"ls","description":"list"},"cwd":"/work"}`
	var seen harness.ToolCall
	out, err := runHook(t, bash, func(_ context.Context, call harness.ToolCall) (harness.Decision, error) {
		seen = call
		return harness.Decision{Allowed: true}, nil
	})
	if err != nil || out != "" {
		t.Fatalf("allowed: %q, %v", out, err)
	}
	if seen.Kind != harness.Shell || seen.Command != "ls" || seen.Cwd != "/work" || seen.Name != "Bash" {
		t.Fatalf("the gate saw %+v", seen)
	}

	out, _ = runHook(t, bash, deciding(harness.Decision{Allowed: true, Command: "sandbox-exec ls"}))
	var printed struct {
		HookSpecificOutput struct {
			HookEventName            string
			PermissionDecision       string
			PermissionDecisionReason string
			UpdatedInput             map[string]string
		}
	}
	if err := json.Unmarshal([]byte(out), &printed); err != nil {
		t.Fatal(err)
	}
	d := printed.HookSpecificOutput
	if d.HookEventName != "PreToolUse" || d.PermissionDecision != "allow" || d.UpdatedInput["command"] != "sandbox-exec ls" || d.UpdatedInput["description"] != "list" {
		t.Fatalf("wrapped: %s", out)
	}

	out, _ = runHook(t, bash, deciding(harness.Decision{Reason: "not that"}))
	printed.HookSpecificOutput.UpdatedInput = nil
	_ = json.Unmarshal([]byte(out), &printed)
	if d := printed.HookSpecificOutput; d.PermissionDecision != "deny" || d.PermissionDecisionReason != "not that" {
		t.Fatalf("denied: %s", out)
	}

	out, _ = runHook(t, `not json`, deciding(harness.Decision{Allowed: true}))
	if !strings.Contains(out, `"deny"`) {
		t.Fatalf("an unreadable call: %s", out)
	}
}

// A gate that can't be reached is an error, which the bot's program turns
// into a blocked call (exit status 2).
func TestTheHookReturnsAnUnreachableGate(t *testing.T) {
	_, err := runHook(t, `{"tool_name":"Read","tool_input":{"file_path":"/x"}}`, func(context.Context, harness.ToolCall) (harness.Decision, error) {
		return harness.Decision{}, errors.New("no socket")
	})
	if err == nil {
		t.Fatal("no error")
	}
}

// The settings run the hook before every tool call and keep hooks on.
func TestTheSettingsRunTheHook(t *testing.T) {
	data, err := claude.Settings([]string{"/Applications/My Bot/mybot", "gate"})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"disableAllHooks":false,"hooks":{"PreToolUse":[{"hooks":[{"command":"\"/Applications/My Bot/mybot\" gate","type":"command"}],"matcher":"*"}]}}`
	if string(data) != want {
		t.Fatalf("settings = %s", data)
	}
	if _, err := claude.Settings(nil); err == nil {
		t.Fatal("settings with no hook")
	}
}

// Subagents are Claude Code's --agents JSON.
func TestAgentsJSON(t *testing.T) {
	got, err := claude.AgentsJSON([]harness.Agent{{Name: "drafter", Description: "Drafts.", Prompt: "Write.", Model: "opus", Effort: "high"}})
	if err != nil || got != `{"drafter":{"description":"Drafts.","effort":"high","model":"opus","prompt":"Write."}}` {
		t.Fatalf("agents = %s, %v", got, err)
	}
	if got, _ := claude.AgentsJSON(nil); got != "" {
		t.Fatalf("no agents = %q", got)
	}
}
