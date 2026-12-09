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
	"strconv"
	"strings"
	"testing"

	claude "github.com/diagramtale/botropolis-agent-harness-sdk/claudecode"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/harnesstest"
)

// hookEnv, set, makes this test binary the hook, as claude-harness hook
// is: RunHook.
const hookEnv = "CLAUDECODE_TEST_HOOK"

// standInEnv, set, makes this test binary the stand-in claude.
const standInEnv = "CLAUDECODE_TEST_CLAUDE"

func TestMain(m *testing.M) {
	if _, ok := os.LookupEnv(standInEnv); ok {
		// The hook it runs is this binary too, as the hook.
		_ = os.Unsetenv(standInEnv)
		os.Exit(standInClaude(os.Args[1:], os.Stdin, os.Stdout))
	}
	if _, ok := os.LookupEnv(hookEnv); ok {
		if err := claude.RunHook(context.Background(), os.Stdin, os.Stdout); err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(2)
		}
		os.Exit(0)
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

// Claude Code keeps the harness contract, against a stand-in claude
// (standInClaude) whose hook (RunHook) reaches the gate through the
// harness's socket: both this test binary.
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
		options.Env = append(options.Env, hookEnv+"=1")
		options.Gate = gate
		h, err := claude.New(options, claude.Config{Program: program, Hook: []string{self}, Token: func() (string, error) { return "", nil }})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })
		return h
	})
}

// The hook trusts only the harness's own socket: with none in its
// environment, none listening, or one another process holds, it fails,
// which blocks the call.
func TestTheHookTrustsOnlyItsHarness(t *testing.T) {
	const input = `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"ls"},"cwd":"/"}`
	t.Setenv(claude.GateSocketEnv, "")
	if err := claude.RunHook(context.Background(), strings.NewReader(input), io.Discard); err == nil {
		t.Fatal("ran with no socket")
	}
	dir, err := os.MkdirTemp("", "cc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "gate.sock")
	t.Setenv(claude.GateSocketEnv, socket)
	t.Setenv(claude.GatePIDEnv, strconv.Itoa(os.Getpid()))
	if err := claude.RunHook(context.Background(), strings.NewReader(input), io.Discard); err == nil {
		t.Fatal("ran with nothing listening")
	}
	// A server this process holds, but the hook is told to expect another.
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
			_, _ = conn.Write([]byte("allow\n"))
			_ = conn.Close()
		}
	}()
	t.Setenv(claude.GatePIDEnv, strconv.Itoa(os.Getpid()+1))
	err = claude.RunHook(context.Background(), strings.NewReader(input), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "not the harness") {
		t.Fatalf("a socket another process holds: %v", err)
	}
}
