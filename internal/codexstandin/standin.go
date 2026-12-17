// Package codexstandin is a stand-in Codex for the harness's tests: `codex
// exec --json` and `codex login --device-auth` as they behave, with no
// model behind them.
package codexstandin

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/codex"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/mcpgate"
)

// runPrefix is the conformance suite's prompt asking for a shell call.
const runPrefix = "run: "

// configs are a command line's -c settings, by key.
func configs(args []string) map[string]string {
	set := map[string]string{}
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-c" {
			key, value, _ := strings.Cut(args[i+1], "=")
			set[key] = value
			i++
		}
	}
	return set
}

// Codex keeps what `codex exec --json` does with a turn whose tools
// are MCP servers and a PreToolUse hook: it reads the prompt from its
// input, and for a prompt "run: <command>" runs the hook from the
// configuration on a call of the local shell server, and, if the hook
// lets it through, starts that server, with only the variables its
// env_vars names, and calls its shell. It answers with the prompt's text,
// in a thread of its own or the one resumed.
func Codex(args []string, in io.Reader, out io.Writer) int {
	set := configs(args)
	prompt, _ := io.ReadAll(in)
	thread := "thread-new"
	for i, arg := range args {
		if arg == "resume" && i+1 < len(args) {
			thread = args[i+1]
		}
	}
	emit := func(event map[string]any) {
		data, _ := json.Marshal(event)
		out.Write(append(data, '\n'))
	}
	emit(map[string]any{"type": "thread.started", "thread_id": thread})
	text := string(prompt)
	if command, ok := strings.CutPrefix(text, runPrefix); ok {
		output, isError := callShell(set, command)
		call := map[string]any{"type": "mcp_tool_call", "server": codex.ShellServer, "tool": mcpgate.ShellAction, "arguments": map[string]string{"command": command}, "status": "completed",
			"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": output}}}}
		if isError {
			call["status"] = "failed"
			call["error"] = map[string]any{"message": output}
		}
		emit(map[string]any{"type": "item.completed", "item": call})
	}
	emit(map[string]any{"type": "item.completed", "item": map[string]any{"type": "agent_message", "text": "answer: " + text}})
	emit(map[string]any{"type": "turn.completed", "usage": map[string]any{"input_tokens": 10, "cached_input_tokens": 4, "output_tokens": 3}})
	return 0
}

// callShell is the stand-in's call of the local server's shell.
func callShell(set map[string]string, command string) (string, bool) {
	var hook []struct {
		Hooks []struct {
			Command string `json:"command"`
		} `json:"hooks"`
	}
	// The hook setting is TOML's inline form, JSON's but for its keys.
	toml := set["hooks.PreToolUse"]
	for _, key := range []string{"matcher", "hooks", "type", "command"} {
		toml = strings.ReplaceAll(toml, key+"=", `"`+key+`":`)
	}
	if err := json.Unmarshal([]byte(toml), &hook); err != nil || len(hook) == 0 || len(hook[0].Hooks) == 0 {
		return "stand-in codex: no hook in " + set["hooks.PreToolUse"], true
	}
	input, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "mcp__" + codex.ShellServer + "__" + mcpgate.ShellAction, "tool_input": map[string]string{"command": command}})
	hookCmd := exec.Command("sh", "-c", hook[0].Hooks[0].Command)
	hookCmd.Stdin = bytes.NewReader(input)
	printed, err := hookCmd.Output()
	if err != nil {
		return "the hook failed: " + err.Error(), true
	}
	if len(bytes.TrimSpace(printed)) > 0 {
		var decision struct {
			HookSpecificOutput struct {
				PermissionDecisionReason string `json:"permissionDecisionReason"`
			} `json:"hookSpecificOutput"`
		}
		_ = json.Unmarshal(printed, &decision)
		return decision.HookSpecificOutput.PermissionDecisionReason, true
	}
	prefix := "mcp_servers." + codex.ShellServer + "."
	var program string
	var arguments, names []string
	_ = json.Unmarshal([]byte(set[prefix+"command"]), &program)
	_ = json.Unmarshal([]byte(set[prefix+"args"]), &arguments)
	_ = json.Unmarshal([]byte(set[prefix+"env_vars"]), &names)
	server := exec.Command(program, arguments...)
	server.Env = []string{"PATH=" + os.Getenv("PATH")}
	for _, name := range names {
		if value, ok := os.LookupEnv(name); ok {
			server.Env = append(server.Env, name+"="+value)
		}
	}
	toServer, _ := server.StdinPipe()
	fromServer, _ := server.StdoutPipe()
	if err := server.Start(); err != nil {
		return "starting the shell server: " + err.Error(), true
	}
	defer server.Wait()
	defer toServer.Close()
	answers := bufio.NewScanner(fromServer)
	answers.Buffer(make([]byte, 1<<20), 1<<24)
	send := func(id int, method string, params any) map[string]any {
		data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		toServer.Write(append(data, '\n'))
		if !answers.Scan() {
			return nil
		}
		var answer map[string]any
		_ = json.Unmarshal(answers.Bytes(), &answer)
		return answer
	}
	send(1, "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	answer := send(2, "tools/call", map[string]any{"name": mcpgate.ShellAction, "arguments": map[string]string{"command": command}})
	result, _ := answer["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		return "no result", true
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	isError, _ := result["isError"].(bool)
	return text, isError
}

// Login is `codex login --device-auth`: it prints the address and
// code as Codex does, and, once the file STANDIN_APPROVE names exists,
// writes a sign-in to CODEX_HOME and ends.
func Login(args []string) int {
	if len(args) != 1 || args[0] != "--device-auth" {
		return 2
	}
	fmt.Println("Follow these steps to sign in with ChatGPT using device code authorization:")
	fmt.Println("1. Open this link in your browser and sign in to your account")
	fmt.Println("   https://auth.example.test/codex/device")
	fmt.Println("2. Enter this one-time code (expires in 15 minutes)")
	fmt.Println("   ABCD-12345")
	approve := os.Getenv("STANDIN_APPROVE")
	for {
		if _, err := os.Stat(approve); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if os.Getenv("STANDIN_LOGIN_FAIL") != "" {
		// The code ran out before it was used, and Codex says which
		// code in its last line.
		fmt.Println("Error: device code ABCD-12345 expired before it was used")
		return 1
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("CODEX_HOME"), "auth.json"), []byte(`{"tokens":{"access_token":"secret-token-value"}}`), 0o600); err != nil {
		return 1
	}
	fmt.Println("Successfully logged in")
	return 0
}
