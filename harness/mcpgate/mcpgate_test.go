package mcpgate

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// gate listens with decide and puts its address in this process's
// environment, as a harness puts it in its proxies'.
func gate(t *testing.T, decide Decide) *[]Request {
	t.Helper()
	var mu sync.Mutex
	seen := &[]Request{}
	server, err := Listen(func(ctx context.Context, r Request) harness.Decision {
		mu.Lock()
		*seen = append(*seen, r)
		mu.Unlock()
		return decide(ctx, r)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	for _, kv := range server.Env() {
		name, value, _ := strings.Cut(kv, "=")
		t.Setenv(name, value)
	}
	return seen
}

// session runs serve on a pipe, and returns a function sending a request
// and reading its answer.
func session(t *testing.T, serve func(in io.Reader, out io.Writer) error) func(id int, method string, params any) map[string]any {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- serve(inR, outW); _ = outW.Close() }()
	t.Cleanup(func() {
		_ = inW.Close()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("the server did not end with its input")
		}
	})
	answers := bufio.NewScanner(outR)
	return func(id int, method string, params any) map[string]any {
		data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if _, err := inW.Write(append(data, '\n')); err != nil {
			t.Fatal(err)
		}
		if !answers.Scan() {
			t.Fatal("no answer")
		}
		var answer map[string]any
		if err := json.Unmarshal(answers.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		return answer
	}
}

func text(answer map[string]any) (string, bool) {
	result, _ := answer["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		return "", false
	}
	first, _ := content[0].(map[string]any)
	s, _ := first["text"].(string)
	isError, _ := result["isError"].(bool)
	return s, isError
}

func shell(t *testing.T) func(id int, method string, params any) map[string]any {
	t.Setenv(CwdEnv, t.TempDir())
	return session(t, func(in io.Reader, out io.Writer) error { return Shell(context.Background(), "agent", in, out) })
}

func TestShellListsItsTool(t *testing.T) {
	gate(t, func(context.Context, Request) harness.Decision { return harness.Decision{Allowed: true} })
	call := shell(t)
	if answer := call(1, "initialize", map[string]any{"protocolVersion": "2025-06-18"}); answer["result"] == nil {
		t.Fatalf("initialize = %v", answer)
	}
	tools := call(2, "tools/list", nil)["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != ShellAction {
		t.Fatalf("tools = %v", tools)
	}
}

func TestShellRunsWhatTheGateAllows(t *testing.T) {
	seen := gate(t, func(context.Context, Request) harness.Decision { return harness.Decision{Allowed: true} })
	t.Setenv(harness.ConversationEnv, "chat-1")
	call := shell(t)
	out, isError := text(call(1, "tools/call", map[string]any{"name": ShellAction, "arguments": map[string]any{"command": "echo hello"}}))
	if isError || strings.TrimSpace(out) != "hello" {
		t.Fatalf("result = %q (error %v)", out, isError)
	}
	if len(*seen) != 1 || (*seen)[0].Server != "agent" || (*seen)[0].Action != ShellAction || (*seen)[0].Conversation != "chat-1" {
		t.Fatalf("the gate saw %+v", *seen)
	}
}

func TestShellRefusedDoesNotRun(t *testing.T) {
	gate(t, func(context.Context, Request) harness.Decision { return harness.Decision{Reason: "no shell here"} })
	call := shell(t)
	marker := filepath.Join(t.TempDir(), "ran")
	out, isError := text(call(1, "tools/call", map[string]any{"name": ShellAction, "arguments": map[string]any{"command": "touch " + marker}}))
	if !isError || out != "no shell here" {
		t.Fatalf("result = %q (error %v)", out, isError)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a refused command ran")
	}
}

func TestShellRunsTheGatesCommand(t *testing.T) {
	gate(t, func(context.Context, Request) harness.Decision {
		return harness.Decision{Allowed: true, Command: "echo instead"}
	})
	call := shell(t)
	out, _ := text(call(1, "tools/call", map[string]any{"name": ShellAction, "arguments": map[string]any{"command": "echo mine"}}))
	if strings.TrimSpace(out) != "instead" {
		t.Fatalf("result = %q", out)
	}
}

func TestNoGateRefuses(t *testing.T) {
	t.Setenv(SocketEnv, "")
	t.Setenv(PIDEnv, "")
	call := shell(t)
	marker := filepath.Join(t.TempDir(), "ran")
	out, isError := text(call(1, "tools/call", map[string]any{"name": ShellAction, "arguments": map[string]any{"command": "touch " + marker}}))
	if !isError || !strings.Contains(out, "not reachable") {
		t.Fatalf("result = %q (error %v)", out, isError)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a command ran with no gate")
	}
}

func TestAGateOfAnotherProcessIsNotBelieved(t *testing.T) {
	gate(t, func(context.Context, Request) harness.Decision { return harness.Decision{Allowed: true} })
	t.Setenv(PIDEnv, "1")
	if _, err := Ask(context.Background(), Request{Server: "agent", Action: ShellAction}); err == nil || !strings.Contains(err.Error(), "not the harness") {
		t.Fatalf("err = %v", err)
	}
}

// echoServer is an MCP server, this test binary, that answers each
// request with its method and params.
func echoServer(t *testing.T) []string {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return []string{exe, "-test.run=TestHelperEchoServer"}
}

func TestHelperEchoServer(t *testing.T) {
	if os.Getenv("MCPGATE_ECHO") != "1" {
		t.Skip("a helper")
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var m message
		_ = json.Unmarshal(scanner.Bytes(), &m)
		if len(m.ID) == 0 {
			continue
		}
		data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{
			"content": []any{map[string]any{"type": "text", "text": m.Method + " " + string(m.Params)}},
		}})
		os.Stdout.Write(append(data, '\n'))
	}
	os.Exit(0)
}

func proxy(t *testing.T) func(id int, method string, params any) map[string]any {
	t.Setenv("MCPGATE_ECHO", "1")
	upstream := echoServer(t)
	return session(t, func(in io.Reader, out io.Writer) error {
		return Proxy(context.Background(), "host", upstream, in, out)
	})
}

func TestProxyPassesWhatTheGateAllows(t *testing.T) {
	seen := gate(t, func(context.Context, Request) harness.Decision { return harness.Decision{Allowed: true} })
	call := proxy(t)
	if out, _ := text(call(1, "tools/list", nil)); !strings.HasPrefix(out, "tools/list") {
		t.Fatalf("tools/list = %q", out)
	}
	out, isError := text(call(2, "tools/call", map[string]any{"name": "send", "arguments": map[string]any{"text": "hi"}}))
	if isError || !strings.Contains(out, `"send"`) {
		t.Fatalf("result = %q", out)
	}
	if len(*seen) != 1 || (*seen)[0].Server != "host" || (*seen)[0].Action != "send" || string((*seen)[0].Input) != `{"text":"hi"}` {
		t.Fatalf("the gate saw %+v", *seen)
	}
}

func TestProxyRefusesWhatTheGateRefuses(t *testing.T) {
	gate(t, func(context.Context, Request) harness.Decision { return harness.Decision{Reason: "not that one"} })
	call := proxy(t)
	out, isError := text(call(1, "tools/call", map[string]any{"name": "send"}))
	if !isError || out != "not that one" {
		t.Fatalf("result = %q (error %v)", out, isError)
	}
}

func TestProxyRefusesACommandInstead(t *testing.T) {
	gate(t, func(context.Context, Request) harness.Decision {
		return harness.Decision{Allowed: true, Command: "true"}
	})
	call := proxy(t)
	if out, isError := text(call(1, "tools/call", map[string]any{"name": "send"})); !isError || !strings.Contains(out, "refused") {
		t.Fatalf("result = %q (error %v)", out, isError)
	}
}
