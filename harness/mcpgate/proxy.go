package mcpgate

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
	"strings"
	"sync"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// ShellAction is the one tool of the shell server (Shell): it runs a
// command with sh, its output the call's result.
const ShellAction = "shell"

// maxLine is the longest MCP message read.
const maxLine = 64 * 1024 * 1024

// message is the part of a JSON-RPC message a proxy reads.
type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
}

// callParams are a tools/call's.
type callParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// writer writes whole lines, one at a time.
type writer struct {
	mu  sync.Mutex
	out io.Writer
}

func (w *writer) line(data []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	data = bytes.TrimRight(data, "\n")
	if _, err := w.out.Write(append(append([]byte(nil), data...), '\n')); err != nil {
		return err
	}
	return nil
}

func (w *writer) reply(id json.RawMessage, result any) error {
	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	if err != nil {
		return err
	}
	return w.line(data)
}

func (w *writer) fail(id json.RawMessage, code int, text string) error {
	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": text}})
	if err != nil {
		return err
	}
	return w.line(data)
}

// toolResult is an MCP tools/call result of text.
func toolResult(text string, isError bool) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "isError": isError}
}

// refusal is the reason a call was refused, as its result says it.
func refusal(decision harness.Decision, err error) string {
	if err != nil {
		return "Refused: " + err.Error()
	}
	if decision.Reason == "" {
		return "Refused by the gate."
	}
	return decision.Reason
}

// Proxy serves the MCP server server, started from upstream, to the agent
// on in and out: every message passes through as it is, save a
// tools/call, which goes on only once the gate allows it, and is answered
// with the gate's reason when it does not. A command to run instead
// (harness.Decision.Command) is for a shell: a tool here can't run one, so
// its call is refused. It returns when in ends, the server's input closed.
func Proxy(ctx context.Context, server string, upstream []string, in io.Reader, out io.Writer) error {
	if len(upstream) == 0 {
		return errors.New("mcpgate: no server to proxy")
	}
	cmd := exec.CommandContext(ctx, upstream[0], upstream[1:]...)
	cmd.Stderr = os.Stderr
	toServer, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	fromServer, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("mcpgate: starting %s: %w", server, err)
	}
	agent := &writer{out: out}
	upstreamWriter := &writer{out: toServer}
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanner := bufio.NewScanner(fromServer)
		scanner.Buffer(make([]byte, 64*1024), maxLine)
		for scanner.Scan() {
			_ = agent.line(scanner.Bytes())
		}
	}()
	var calls sync.WaitGroup
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), maxLine)
	for scanner.Scan() {
		line := append([]byte(nil), scanner.Bytes()...)
		var m message
		if json.Unmarshal(line, &m) != nil || m.Method != "tools/call" || len(m.ID) == 0 {
			_ = upstreamWriter.line(line)
			continue
		}
		calls.Add(1)
		go func() {
			defer calls.Done()
			var params callParams
			_ = json.Unmarshal(m.Params, &params)
			decision, err := Ask(ctx, Request{Server: server, Action: params.Name, Input: params.Arguments, Cwd: os.Getenv(CwdEnv)})
			if err == nil && decision.Allowed && decision.Command != "" {
				decision = harness.Decision{Reason: "The gate gave a command to run instead, which " + server + "'s tools can't run: refused."}
			}
			if err != nil || !decision.Allowed {
				_ = agent.reply(m.ID, toolResult(refusal(decision, err), true))
				return
			}
			_ = upstreamWriter.line(line)
		}()
	}
	calls.Wait()
	_ = toServer.Close()
	<-done
	_ = cmd.Wait()
	return scanner.Err()
}

// Shell serves an MCP server of one tool, ShellAction, under the name
// server: a call goes to the gate first, and runs with sh only once it is
// allowed, the command the gate gives instead if it gives one, in the
// folder CwdEnv names. Its output, standard error with it, is the result;
// a command that fails is an error result. It returns when in ends.
func Shell(ctx context.Context, server string, in io.Reader, out io.Writer) error {
	agent := &writer{out: out}
	var calls sync.WaitGroup
	defer calls.Wait()
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), maxLine)
	for scanner.Scan() {
		var m message
		if err := json.Unmarshal(scanner.Bytes(), &m); err != nil {
			continue
		}
		if len(m.ID) == 0 {
			// A notification: none needs an answer.
			continue
		}
		switch m.Method {
		case "initialize":
			var params struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(m.Params, &params)
			if params.ProtocolVersion == "" {
				params.ProtocolVersion = "2025-06-18"
			}
			_ = agent.reply(m.ID, map[string]any{
				"protocolVersion": params.ProtocolVersion,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": server, "version": "1"},
			})
		case "ping":
			_ = agent.reply(m.ID, map[string]any{})
		case "tools/list":
			_ = agent.reply(m.ID, map[string]any{"tools": []any{map[string]any{
				"name":        ShellAction,
				"description": "Run a shell command with sh in the work folder, and return its output.",
				"inputSchema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"command": map[string]any{"type": "string", "description": "The command line."}},
					"required":   []string{"command"},
				},
			}}})
		case "tools/call":
			calls.Add(1)
			go func(m message) {
				defer calls.Done()
				_ = agent.reply(m.ID, runShell(ctx, server, m.Params))
			}(m)
		default:
			_ = agent.fail(m.ID, -32601, "no method "+m.Method)
		}
	}
	return scanner.Err()
}

// runShell is a shell call's result: refused, or run as the gate says.
func runShell(ctx context.Context, server string, raw json.RawMessage) map[string]any {
	var params callParams
	_ = json.Unmarshal(raw, &params)
	if params.Name != ShellAction {
		return toolResult("No tool "+params.Name+".", true)
	}
	var input struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(params.Arguments, &input); err != nil || strings.TrimSpace(input.Command) == "" {
		return toolResult("The call gives no command.", true)
	}
	cwd := os.Getenv(CwdEnv)
	decision, err := Ask(ctx, Request{Server: server, Action: ShellAction, Input: params.Arguments, Cwd: cwd})
	if err != nil || !decision.Allowed {
		return toolResult(refusal(decision, err), true)
	}
	command := input.Command
	if decision.Command != "" {
		command = decision.Command
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = cwd
	output, err := cmd.CombinedOutput()
	if err != nil {
		text := string(output)
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		return toolResult(text+err.Error(), true)
	}
	return toolResult(string(output), false)
}
