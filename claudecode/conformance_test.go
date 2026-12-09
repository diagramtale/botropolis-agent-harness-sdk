package claudecode_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	claude "github.com/diagramtale/botropolis-agent-harness-sdk/claudecode"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/harnesstest"
)

// hookSocketEnv names, in the hook process's environment, the socket of
// the test's gate: this test binary, started with it, is the gate hook.
const hookSocketEnv = "CLAUDECODE_TEST_GATE"

// standInEnv, set, makes this test binary the stand-in claude.
const standInEnv = "CLAUDECODE_TEST_CLAUDE"

func TestMain(m *testing.M) {
	if _, ok := os.LookupEnv(standInEnv); ok {
		// The hook it runs is this binary too, as the hook.
		_ = os.Unsetenv(standInEnv)
		os.Exit(standInClaude(os.Args[1:], os.Stdin, os.Stdout))
	}
	if socket, ok := os.LookupEnv(hookSocketEnv); ok {
		os.Exit(serveHook(socket))
	}
	os.Exit(m.Run())
}

// standInClaude is a stand-in claude for the conformance suite, keeping
// what Claude Code does with a tool call and its PreToolUse hook: it reads
// the prompt's stream-json frame and, for a prompt "run: <command>",
// emits a Bash tool_use, runs the hook command from --settings with
// sh -c and the call's PreToolUse input, and then, as the hook says, runs
// the command or the updatedInput's, or does not run it and gives the
// deny's reason (or, at exit status 2, the hook's standard error) as the
// tool_result's error; a hook failing with another status does not block
// the call, as in Claude Code. It answers with the prompt's text, and
// ends when its input does.
func standInClaude(args []string, in io.Reader, out io.Writer) int {
	var settings string
	for i, arg := range args {
		if arg == "--settings" && i+1 < len(args) {
			settings = args[i+1]
		}
	}
	var parsed struct {
		Hooks struct {
			PreToolUse []struct {
				Hooks []struct{ Command string }
			}
		}
	}
	if err := json.Unmarshal([]byte(settings), &parsed); err != nil || len(parsed.Hooks.PreToolUse) == 0 || len(parsed.Hooks.PreToolUse[0].Hooks) == 0 {
		fmt.Fprintf(os.Stderr, "stand-in claude: no PreToolUse hook in --settings %q\n", settings)
		return 1
	}
	hook := parsed.Hooks.PreToolUse[0].Hooks[0].Command
	reader := bufio.NewReader(in)
	line, _ := reader.ReadBytes('\n')
	var frame struct {
		Message struct {
			Content []struct{ Text string }
		}
	}
	_ = json.Unmarshal(line, &frame)
	var prompt string
	if len(frame.Message.Content) > 0 {
		prompt = frame.Message.Content[0].Text
	}
	emit := func(v any) {
		data, _ := json.Marshal(v)
		_, _ = out.Write(append(data, '\n'))
	}
	emit(map[string]any{"type": "system", "subtype": "init", "session_id": "s1", "tools": []string{"Bash"}})
	if command, ok := strings.CutPrefix(prompt, harnesstest.RunPrefix); ok {
		input := map[string]any{"command": command}
		emit(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
			map[string]any{"type": "tool_use", "id": "u1", "name": "Bash", "input": input},
		}}})
		output, isError := runBash(hook, input)
		emit(map[string]any{"type": "user", "message": map[string]any{"content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "u1", "content": output, "is_error": isError},
		}}})
	}
	emit(map[string]any{"type": "result", "result": "you said " + prompt, "is_error": false, "session_id": "s1"})
	_, _ = io.Copy(io.Discard, reader)
	return 0
}

// runBash puts a Bash call through the hook, as Claude Code does, and
// runs it as the hook says: its output, and whether it is an error.
func runBash(hook string, input map[string]any) (string, bool) {
	cwd, _ := os.Getwd()
	hookInput, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": input, "cwd": cwd})
	cmd := exec.Command("sh", "-c", hook)
	cmd.Stdin = bytes.NewReader(hookInput)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	printed, err := cmd.Output()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == 2:
		return "PreToolUse hook blocked the call: " + stderr.String(), true
	case err == nil && len(bytes.TrimSpace(printed)) > 0:
		var decision struct {
			HookSpecificOutput struct {
				PermissionDecision       string
				PermissionDecisionReason string
				UpdatedInput             map[string]any
			}
		}
		if json.Unmarshal(printed, &decision) != nil {
			break
		}
		d := decision.HookSpecificOutput
		if d.PermissionDecision == "deny" {
			return d.PermissionDecisionReason, true
		}
		if d.UpdatedInput != nil {
			input = d.UpdatedInput
		}
	}
	command, _ := input["command"].(string)
	ran, err := exec.Command("sh", "-c", command).CombinedOutput()
	return string(ran), err != nil
}

// serveHook is the gate hook, as a bot's program runs it: Claude Code's
// input on standard input, the decision asked of the gate at socket.
func serveHook(socket string) int {
	decide := func(ctx context.Context, call harness.ToolCall) (harness.Decision, error) {
		var d net.Dialer
		conn, err := d.DialContext(ctx, "unix", socket)
		if err != nil {
			return harness.Decision{}, err
		}
		defer conn.Close()
		if err = json.NewEncoder(conn).Encode(call); err != nil {
			return harness.Decision{}, err
		}
		var decision harness.Decision
		err = json.NewDecoder(conn).Decode(&decision)
		return decision, err
	}
	if err := claude.Hook(claude.Naming{BotServer: "bot"})(context.Background(), os.Stdin, os.Stdout, decide); err != nil {
		os.Stderr.WriteString(err.Error() + "\n")
		return 2
	}
	return 0
}

// serveGate answers each connection's call with gate's decision, until
// the test ends; with no gate, nothing listens.
func serveGate(t *testing.T, gate harness.Gate) string {
	t.Helper()
	socket := filepath.Join(shortDir(t), "gate.sock")
	if gate == nil {
		return socket
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			var call harness.ToolCall
			if json.NewDecoder(conn).Decode(&call) == nil {
				_ = json.NewEncoder(conn).Encode(gate.Decide(context.Background(), call))
			}
			_ = conn.Close()
		}
	}()
	return socket
}

// shortDir is a folder whose path a Unix socket's fits in.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// Claude Code keeps the harness contract, against a stand-in claude
// (standInClaude) and this test binary as its gate hook, both this test
// binary.
func TestClaudeCodeConforms(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	harnesstest.Conformance(t, func(t *testing.T, options harness.Options, gate harness.Gate) harness.Harness {
		folder := t.TempDir()
		program := filepath.Join(folder, "claude")
		script := fmt.Sprintf("#!/bin/sh\n%s=1 exec %q \"$@\"\n", standInEnv, self)
		if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		options.Env = append(options.Env, hookSocketEnv+"="+serveGate(t, gate))
		h, err := claude.New(options, claude.Config{Program: program, Hook: []string{os.Args[0]}, Token: func() (string, error) { return "", nil }})
		if err != nil {
			t.Fatal(err)
		}
		return h
	})
}
