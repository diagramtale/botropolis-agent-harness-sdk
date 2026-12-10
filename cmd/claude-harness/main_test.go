package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diagramtale/botropolis-agent-harness-sdk/claudecode"
	"github.com/diagramtale/botropolis-agent-harness-sdk/claudecode/claudetoken"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/harnesstest"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/wire"
)

// mainEnv, set, makes this test binary claude-harness itself.
const mainEnv = "CLAUDE_HARNESS_TEST_MAIN"

// standInEnv, set, makes this test binary the stand-in claude.
const standInEnv = "CLAUDE_HARNESS_TEST_CLAUDE"

func TestMain(m *testing.M) {
	if _, ok := os.LookupEnv(standInEnv); ok {
		_ = os.Unsetenv(standInEnv)
		os.Exit(standInClaude(os.Args[1:], os.Stdin, os.Stdout))
	}
	if _, ok := os.LookupEnv(mainEnv); ok {
		os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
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

// standIn writes a claude program running the stand-in, and returns
// its path.
func standIn(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "claude")
	script := fmt.Sprintf("#!/bin/sh\n%s=1 exec %q \"$@\"\n", standInEnv, self)
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return program
}

// claude-harness serve keeps the harness contract over the pipe: a host
// starts it, and its stand-in claude's hook, claude-harness hook,
// reaches the host's gate.
func TestServeConforms(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	claude := standIn(t)
	harnesstest.Conformance(t, func(t *testing.T, options harness.Options, gate harness.Gate) harness.Harness {
		options.Gate = gate
		var stderr bytes.Buffer
		c, err := wire.Start(context.Background(), wire.Launcher{
			Command: []string{self, "serve", "--profile", "test", "--claude", claude},
			Env:     []string{mainEnv + "=1", HomeEnv + "=" + t.TempDir()},
			Stderr:  &stderr,
		}, options)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	})
}

func runMain(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// A profile keeps its configuration in its own folder, and status names
// how it is signed in, or the command that signs it in.
func TestProfiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv(HomeEnv, home)
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	// A machine of its own, with no Claude Code of its own signed in.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", "/usr/bin:/bin")
	code, out, _ := runMain(t, "status", "--profile", "ke")
	if code != 1 || !strings.Contains(out, "claude-harness login --profile ke") {
		t.Fatalf("signed out: %d %q", code, out)
	}
	if code, out, _ := runMain(t, "status"); code != 1 || !strings.Contains(out, "run `claude-harness login`") {
		t.Fatalf("default profile: %d %q", code, out)
	}
	config := filepath.Join(home, "ke", "claude")
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, ".claude.json"), []byte(`{"oauthAccount":{"emailAddress":"owner@example.com"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runMain(t, "status", "--profile", "ke"); code != 0 || !strings.Contains(out, "owner@example.com") {
		t.Fatalf("signed in: %d %q", code, out)
	}
	for _, bad := range []string{"../x", "a/b", ".hidden", ""} {
		if code, _, errs := runMain(t, "status", "--profile", bad); code == 0 || !strings.Contains(errs, "profile name") {
			t.Errorf("profile %q: %d %q", bad, code, errs)
		}
	}
}

// version prints the version; an unknown command is refused.
func TestCommands(t *testing.T) {
	if code, out, _ := runMain(t, "version"); code != 0 || out != "claude-harness dev\n" {
		t.Fatalf("version: %d %q", code, out)
	}
	if code, _, errs := runMain(t, "frobnicate"); code != 2 || !strings.Contains(errs, "usage") {
		t.Fatalf("unknown: %d %q", code, errs)
	}
	if code, _, _ := runMain(t); code != 2 {
		t.Fatal("no command ran")
	}
	t.Setenv(claudecode.GateSocketEnv, "")
	if code, _, errs := runMain(t, "hook"); code != 2 || !strings.Contains(errs, "only under claude-harness") {
		t.Fatalf("hook outside serve: %d %q", code, errs)
	}
}

// login signs a profile in: with Claude's own /login into the profile's
// configuration, or, with --token, a pasted token kept in the Keychain
// item of the profile.
func TestLogin(t *testing.T) {
	home := t.TempDir()
	t.Setenv(HomeEnv, home)
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	bin := t.TempDir()
	// A claude whose interactive session signs in, and whose setup-token
	// prints a token.
	claude := filepath.Join(bin, "claude")
	script := `#!/bin/sh
if [ "$1" = setup-token ]; then echo "your token: sk-ant-oat01-Test_token-1"; exit 0; fi
printf '%s' '{"oauthAccount":{"emailAddress":"owner@example.com"}}' > "$CLAUDE_CONFIG_DIR/.claude.json"
`
	if err := os.WriteFile(claude, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runMain(t, "login", "--profile", "ke", "--claude", claude)
	if code != 0 || !strings.Contains(out, "Profile ke is signed in as owner@example.com") {
		t.Fatalf("login: %d %q %q", code, out, errs)
	}
	if _, err := os.Stat(filepath.Join(home, "ke", "claude", ".claude.json")); err != nil {
		t.Fatalf("the login is not in the profile's configuration: %v", err)
	}

	// A stand-in security that keeps what it is told on stdin.
	kept := filepath.Join(bin, "kept")
	security := filepath.Join(bin, "security")
	if err := os.WriteFile(security, []byte("#!/bin/sh\ncat > "+kept+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := keychainOf
	keychainOf = func(profile string) claudetoken.Keychain {
		k := old(profile)
		k.Security = security
		return k
	}
	t.Cleanup(func() { keychainOf = old })
	var stdout, stderr bytes.Buffer
	code = run([]string{"login", "--profile", "work", "--token", "--claude", claude}, strings.NewReader("sk-ant-oat01-Test_token-1\n"), &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "Claude is signed in.") {
		t.Fatalf("login --token: %d %q %q", code, stdout.String(), stderr.String())
	}
	data, err := os.ReadFile(kept)
	if err != nil {
		t.Fatal(err)
	}
	if want := `-s "com.diagramtale.claude-harness.token" -a "work" -w "sk-ant-oat01-Test_token-1"`; !strings.Contains(string(data), want) {
		t.Fatalf("kept %q, want %q", data, want)
	}
	stdout.Reset()
	code = run([]string{"login", "--profile", "work", "--token", "--claude", claude}, strings.NewReader("not-a-token\n"), &stdout, &stderr)
	if code == 0 {
		t.Fatal("a bad token was kept")
	}
}

// The default profile uses the machine's own Claude Code sign-in when it
// is signed in there; a named profile keeps its own. (W12.3)
func TestTheDefaultProfileUsesTheMachinesSignIn(t *testing.T) {
	t.Setenv(HomeEnv, t.TempDir())
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	user := t.TempDir()
	t.Setenv("HOME", user)
	t.Setenv("PATH", "/usr/bin:/bin")
	claude := filepath.Join(user, ".local", "bin", "claude")
	if err := os.MkdirAll(filepath.Dir(claude), 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$1 $2" in
"--version ") echo "2.1.330 (Claude Code)" ;;
"auth status") if [ -z "$CLAUDE_CONFIG_DIR" ]; then echo '{"loggedIn":true,"email":"machine@example.com"}'; else echo '{"loggedIn":false}'; exit 1; fi ;;
esac
`
	if err := os.WriteFile(claude, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runMain(t, "status"); code != 0 || !strings.Contains(out, "this machine's Claude Code sign-in (machine@example.com)") {
		t.Fatalf("default profile: %d %q", code, out)
	}
	if code, out, _ := runMain(t, "status", "--profile", "work"); code != 1 || !strings.Contains(out, "isn't signed in") {
		t.Fatalf("a named profile: %d %q", code, out)
	}
}
