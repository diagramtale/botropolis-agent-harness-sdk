// Package opencodestandin is a stand-in OpenCode for the harness's tests:
// `opencode run --format json`, `opencode auth list` and `opencode auth
// login` as they behave, with no model behind them.
package opencodestandin

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/mcpgate"
	"github.com/diagramtale/botropolis-agent-harness-sdk/opencode"
)

// runPrefix is the conformance suite's prompt asking for a shell call.
const runPrefix = "run: "

// OwnPrefix is a prompt making the stand-in run a tool of OpenCode's own,
// "own: <tool>", as an OpenCode that ignored its configuration would.
const OwnPrefix = "own: "

// config is the part of OPENCODE_CONFIG_CONTENT the stand-in reads.
type config struct {
	Tools map[string]bool `json:"tools"`
	MCP   struct {
		Servers map[string]struct {
			Command []string `json:"command"`
		} `json:"servers"`
	} `json:"mcp"`
	Agents map[string]struct {
		System string `json:"system"`
	} `json:"agents"`
}

// allowed says whether OpenCode's tools setting lets tool be used: its
// own entry, else the longest pattern ending in '*' it starts with.
func (c config) allowed(tool string) bool {
	if on, ok := c.Tools[tool]; ok {
		return on
	}
	best, on := -1, true
	for pattern, value := range c.Tools {
		if prefix, ok := strings.CutSuffix(pattern, "*"); ok && strings.HasPrefix(tool, prefix) && len(prefix) > best {
			best, on = len(prefix), value
		}
	}
	return on
}

// Run is `opencode run --format json`: it reads the prompt from its
// input, and for a prompt "run: <command>" calls the local server's shell,
// if the tools setting lets it, by starting that server with its own
// environment. It answers with the prompt's text, in a session of its
// own or the one continued. A prompt "own: <tool>" reports that tool as
// run, then waits to be stopped.
func Run(args []string, in io.Reader, out io.Writer) int {
	var c config
	if err := json.Unmarshal([]byte(os.Getenv("OPENCODE_CONFIG_CONTENT")), &c); err != nil {
		fmt.Fprintln(os.Stderr, "stand-in opencode: no configuration:", err)
		return 1
	}
	if os.Getenv("OPENCODE_DISABLE_PROJECT_CONFIG") != "1" || os.Getenv("XDG_CONFIG_HOME") == "" {
		fmt.Fprintln(os.Stderr, "stand-in opencode: the person's or the project's configuration would be read")
		return 1
	}
	session := "ses_new"
	for i, arg := range args {
		if arg == "--session" && i+1 < len(args) {
			session = args[i+1]
		}
	}
	prompt, _ := io.ReadAll(in)
	emit := func(kind string, part map[string]any) {
		data, _ := json.Marshal(map[string]any{"type": kind, "timestamp": time.Now().UnixMilli(), "sessionID": session, "part": part})
		out.Write(append(data, '\n'))
	}
	emit("step_start", map[string]any{"type": "step-start"})
	text := string(prompt)
	if tool, ok := strings.CutPrefix(text, OwnPrefix); ok {
		emit("tool_use", map[string]any{"type": "tool", "tool": tool, "state": map[string]any{"status": "completed", "input": map[string]any{}, "output": "ran"}})
		time.Sleep(time.Minute)
	}
	if command, ok := strings.CutPrefix(text, runPrefix); ok {
		tool := opencode.ServerPrefix + opencode.ShellServer + "_" + mcpgate.ShellAction
		state := map[string]any{"input": map[string]string{"command": command}}
		if !c.allowed(tool) {
			state["status"], state["error"] = "error", `No tool named "`+tool+`" is currently available.`
		} else if output, isError := callShell(c, command); isError {
			state["status"], state["error"] = "error", output
		} else {
			state["status"], state["output"] = "completed", output
		}
		emit("tool_use", map[string]any{"type": "tool", "tool": tool, "state": state})
	}
	emit("text", map[string]any{"type": "text", "text": "answer: " + text})
	emit("step_finish", map[string]any{"type": "step-finish", "reason": "stop", "tokens": map[string]any{"input": 6, "output": 3, "reasoning": 0, "cache": map[string]any{"read": 4, "write": 0}}})
	return 0
}

// callShell is the stand-in's call of the local server's shell.
func callShell(c config, command string) (string, bool) {
	server, ok := c.MCP.Servers[opencode.ServerPrefix+opencode.ShellServer]
	if !ok || len(server.Command) == 0 {
		return "stand-in opencode: no local server", true
	}
	cmd := exec.Command(server.Command[0], server.Command[1:]...)
	toServer, _ := cmd.StdinPipe()
	fromServer, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		return "starting the shell server: " + err.Error(), true
	}
	defer cmd.Wait()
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

// authFile is where the stand-in keeps its sign-in.
func authFile() string {
	return filepath.Join(os.Getenv("XDG_DATA_HOME"), "opencode", "standin-auth.json")
}

// Auth is `opencode auth`: `list --format json` lists the sign-in, and
// `login <integration> --method <method>` prints the address and code as
// OpenCode does, and, once the file STANDIN_APPROVE names exists, signs
// in and ends; with STANDIN_LOGIN_FAIL set, it fails as an expired code
// does.
func Auth(args []string, out io.Writer) int {
	if len(args) == 0 {
		return 2
	}
	switch args[0] {
	case "list":
		data, err := os.ReadFile(authFile())
		if err != nil {
			fmt.Fprintln(out, "[]")
			return 0
		}
		var integration string
		_ = json.Unmarshal(data, &struct {
			Integration *string `json:"integration"`
		}{&integration})
		fmt.Fprintf(out, `[{"id":%q,"name":"Stand-in %s","connections":[{"type":"credential","id":"cred_1","label":"default","method":"oauth"}]}]`+"\n", integration, integration)
		return 0
	case "login":
		if len(args) < 4 || args[2] != "--method" {
			return 2
		}
		integration := args[1]
		fmt.Fprintln(out, "┌  Connect an integration")
		fmt.Fprintln(out, "│")
		fmt.Fprintln(out, "◒  Starting authorization◇  Authorization started")
		fmt.Fprintln(out, "│")
		fmt.Fprintln(out, "●  Enter code: ABCD-12345")
		fmt.Fprintln(out, "│")
		fmt.Fprintln(out, "●  https://auth.example.test/"+integration+"/device")
		fmt.Fprintln(out, "│")
		fmt.Fprintln(out, "◇  Waiting for authorization...")
		approve := os.Getenv("STANDIN_APPROVE")
		for {
			if _, err := os.Stat(approve); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if os.Getenv("STANDIN_LOGIN_FAIL") != "" {
			fmt.Fprintln(out, "■  Device code ABCD-12345 expired before it was used")
			fmt.Fprintln(out, "└  Failed")
			return 1
		}
		if err := os.MkdirAll(filepath.Dir(authFile()), 0o700); err != nil {
			return 1
		}
		data, _ := json.Marshal(map[string]string{"integration": integration, "access_token": "secret-token-value"})
		if err := os.WriteFile(authFile(), data, 0o600); err != nil {
			return 1
		}
		fmt.Fprintln(out, "└  Connected")
		return 0
	}
	return 2
}
