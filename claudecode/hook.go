package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// hookInput is the part of Claude Code's PreToolUse input the gate reads.
type hookInput struct {
	Tool  string          `json:"tool_name"`
	Input json.RawMessage `json:"tool_input"`
	Cwd   string          `json:"cwd"`
}

// Decide asks the gate on a call: an error is a gate that could not be
// reached.
type Decide func(context.Context, harness.ToolCall) (harness.Decision, error)

// Hook is the gate as Claude Code's PreToolUse hook reaches it, on the
// harness's side of its socket (RunHook): it reads Claude Code's input,
// asks decide on the call as naming reads it, and prints the decision:
// nothing to let it run as it is, the command to run instead as its
// updatedInput, or a deny with the reason. A call it cannot read is
// denied; an error from decide is returned, and the call is then blocked.
func Hook(naming Naming) func(ctx context.Context, in io.Reader, out io.Writer, decide Decide) error {
	return func(ctx context.Context, in io.Reader, out io.Writer, decide Decide) error {
		var input hookInput
		data, err := io.ReadAll(in)
		if err == nil {
			err = json.Unmarshal(data, &input)
		}
		if err != nil || input.Tool == "" {
			return writeDecision(out, nil, harness.Decision{Reason: "the gate could not read the tool call"})
		}
		call := naming.Call(input.Tool, input.Input, input.Cwd)
		decision, err := decide(ctx, call)
		if err != nil {
			return err
		}
		return writeDecision(out, input.Input, decision)
	}
}

// writeDecision prints a decision as Claude Code's hook output.
func writeDecision(out io.Writer, input json.RawMessage, decision harness.Decision) error {
	if !decision.Allowed {
		return json.NewEncoder(out).Encode(map[string]any{
			"hookSpecificOutput": map[string]any{
				"hookEventName":            "PreToolUse",
				"permissionDecision":       "deny",
				"permissionDecisionReason": decision.Reason,
			},
		})
	}
	if decision.Command == "" {
		return nil
	}
	var fields map[string]any
	if err := json.Unmarshal(input, &fields); err != nil || fields == nil {
		// A command to run instead, for a call with no input to put it in:
		// refused, as the contract says.
		return writeDecision(out, nil, harness.Decision{Reason: "the gate could not rewrite the call's command"})
	}
	fields["command"] = decision.Command
	return json.NewEncoder(out).Encode(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":      "PreToolUse",
			"permissionDecision": "allow",
			"updatedInput":       fields,
		},
	})
}

// readDecision reads Claude Code's hook output back into a decision:
// nothing printed lets the call run as it is.
func readDecision(out []byte) (harness.Decision, error) {
	if len(bytes.TrimSpace(out)) == 0 {
		return harness.Decision{Allowed: true}, nil
	}
	var printed struct {
		HookSpecificOutput struct {
			PermissionDecision       string
			PermissionDecisionReason string
			UpdatedInput             struct{ Command string }
		}
	}
	if err := json.Unmarshal(out, &printed); err != nil {
		return harness.Decision{}, fmt.Errorf("the gate hook printed %q", out)
	}
	d := printed.HookSpecificOutput
	if d.PermissionDecision == "deny" {
		return harness.Decision{Reason: d.PermissionDecisionReason}, nil
	}
	return harness.Decision{Allowed: true, Command: d.UpdatedInput.Command}, nil
}

// Settings are the Claude settings that make Claude Code run hook, a
// command line, before every tool call, and keep hooks on whatever a
// settings file says.
func Settings(hook []string) ([]byte, error) {
	if len(hook) == 0 {
		return nil, errors.New("no gate hook: every tool call must go through the gate")
	}
	// The program quoted, as its path may hold spaces; a plain argument,
	// such as gate, as it is.
	quoted := make([]string, len(hook))
	for i, word := range hook {
		quoted[i] = word
		if i == 0 || !plainWord.MatchString(word) {
			quoted[i] = strconv.Quote(word)
		}
	}
	return json.Marshal(map[string]any{
		"disableAllHooks": false,
		"hooks": map[string]any{
			"PreToolUse": []any{map[string]any{
				"matcher": "*",
				"hooks":   []any{map[string]any{"type": "command", "command": strings.Join(quoted, " ")}},
			}},
		},
	})
}

// plainWord is an argument the shell reads as it is.
var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./=-]+$`)

// runHook runs the hook command as Claude Code would, with env added to
// this process's environment and input on its standard input, and returns
// what it printed.
func runHook(ctx context.Context, command []string, env []string, input []byte) ([]byte, error) {
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
