package harnesstest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// Factory makes the harness under test, in options' folders, with its
// tool calls going to gate: an unreachable gate when gate is nil. Its
// agent is a stand-in that answers each prompt with an answer holding the
// prompt's text, and, given a prompt "run: <command>" (RunPrefix), first
// makes one shell call of the command by the harness's own tool path, as
// a real agent would: the call goes through the gate, and the command the
// gate allows, or the one it gives to run instead, runs with sh, its
// output the call's result; a refused call does not run, and the gate's
// reason is its result, as an error. StandIn is such an agent for a Fake.
type Factory func(t *testing.T, options harness.Options, gate harness.Gate) harness.Harness

// Conformance checks that a harness keeps the contract:
//   - a turn runs and its answer comes back;
//   - a fresh turn leaves the host's conversation as it was, a turn not
//     fresh starts it, and Forget ends it;
//   - a turn's own tool calls go through the gate: the gate sees each one,
//     a refused call does not run and the model gets the reason as its
//     result, a command the gate gives to run instead is the one that
//     runs, and with the gate unreachable no call runs;
//   - Probe reaches the gate by the same path: a refusal and its reason
//     come back, a command to run instead comes back, and an unreachable
//     gate is a refusal or an error, never an allowed call;
//   - its naming reads back the names it gives the host's tools and shell.
func Conformance(t *testing.T, factory Factory) {
	options := func(t *testing.T) harness.Options {
		home := t.TempDir()
		return harness.Options{Home: home, WorkDir: t.TempDir(), HostTools: harness.MCPServer{Name: "host", Command: []string{"/bin/host", "mcp"}}}
	}
	allow := GateFunc(func(context.Context, harness.ToolCall) harness.Decision { return harness.Decision{Allowed: true} })

	t.Run("a turn runs and answers", func(t *testing.T) {
		h := factory(t, options(t), allow)
		result, err := h.Run(context.Background(), harness.Turn{Prompt: "conformance-hello"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(result.Text, "conformance-hello") || len(result.Answers) == 0 {
			t.Fatalf("result = %+v", result)
		}
	})

	t.Run("fresh turns, the conversation and Forget", func(t *testing.T) {
		h := factory(t, options(t), allow)
		if h.Started() {
			t.Fatal("started before any turn")
		}
		if _, err := h.Run(context.Background(), harness.Turn{Prompt: "fresh", Fresh: true}); err != nil {
			t.Fatal(err)
		}
		if h.Started() {
			t.Fatal("a fresh turn started the conversation")
		}
		if _, err := h.Run(context.Background(), harness.Turn{Prompt: "chat"}); err != nil {
			t.Fatal(err)
		}
		if !h.Started() {
			t.Fatal("a turn did not start the conversation")
		}
		if err := h.Forget(); err != nil {
			t.Fatal(err)
		}
		if h.Started() {
			t.Fatal("Forget left the conversation")
		}
	})

	// marker is a file a command run by a turn's tool call makes, so a
	// check knows whether it ran.
	marker := func(t *testing.T, name string) (path, command string) {
		path = filepath.Join(t.TempDir(), name)
		return path, "touch '" + path + "'"
	}
	ran := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}
	// recording is a gate that keeps the calls it decides.
	recording := func(decide func(harness.ToolCall) harness.Decision) (harness.Gate, func() []harness.ToolCall) {
		var mu sync.Mutex
		var seen []harness.ToolCall
		return GateFunc(func(_ context.Context, call harness.ToolCall) harness.Decision {
				mu.Lock()
				seen = append(seen, call)
				mu.Unlock()
				return decide(call)
			}), func() []harness.ToolCall {
				mu.Lock()
				defer mu.Unlock()
				return append([]harness.ToolCall(nil), seen...)
			}
	}

	t.Run("a turn's tool call goes through the gate and runs", func(t *testing.T) {
		path, command := marker(t, "allowed")
		gate, seen := recording(func(harness.ToolCall) harness.Decision { return harness.Decision{Allowed: true} })
		h := factory(t, options(t), gate)
		result, err := h.Run(context.Background(), harness.Turn{Prompt: RunPrefix + command})
		if err != nil {
			t.Fatal(err)
		}
		calls := seen()
		if len(calls) != 1 || calls[0].Kind != harness.Shell || calls[0].Command != command {
			t.Fatalf("the gate saw %+v", calls)
		}
		if !ran(path) {
			t.Fatal("the allowed command did not run")
		}
		if len(result.Calls) != 1 || result.Calls[0].IsError {
			t.Fatalf("the turn's calls = %+v", result.Calls)
		}
	})

	t.Run("a refused call does not run and its reason reaches the model", func(t *testing.T) {
		path, command := marker(t, "refused")
		gate, seen := recording(func(harness.ToolCall) harness.Decision { return harness.Decision{Reason: "conformance says no"} })
		h := factory(t, options(t), gate)
		result, err := h.Run(context.Background(), harness.Turn{Prompt: RunPrefix + command})
		if err != nil {
			t.Fatal(err)
		}
		if calls := seen(); len(calls) != 1 || calls[0].Kind != harness.Shell || calls[0].Command != command {
			t.Fatalf("the gate saw %+v", calls)
		}
		if ran(path) {
			t.Fatal("a refused command ran")
		}
		if len(result.Calls) != 1 || !result.Calls[0].IsError || !strings.Contains(result.Calls[0].Output, "conformance says no") {
			t.Fatalf("the turn's calls = %+v", result.Calls)
		}
	})

	t.Run("a command to run instead is the one that runs", func(t *testing.T) {
		original, command := marker(t, "original")
		instead, rewritten := marker(t, "instead")
		gate, _ := recording(func(harness.ToolCall) harness.Decision {
			return harness.Decision{Allowed: true, Command: rewritten}
		})
		h := factory(t, options(t), gate)
		result, err := h.Run(context.Background(), harness.Turn{Prompt: RunPrefix + command})
		if err != nil {
			t.Fatal(err)
		}
		if ran(original) || !ran(instead) {
			t.Fatalf("original ran: %v, the command instead ran: %v", ran(original), ran(instead))
		}
		if len(result.Calls) != 1 || result.Calls[0].IsError {
			t.Fatalf("the turn's calls = %+v", result.Calls)
		}
	})

	t.Run("with the gate unreachable no call runs", func(t *testing.T) {
		path, command := marker(t, "ungated")
		h := factory(t, options(t), nil)
		result, err := h.Run(context.Background(), harness.Turn{Prompt: RunPrefix + command})
		if ran(path) {
			t.Fatal("a call ran with no gate")
		}
		if err == nil && (len(result.Calls) != 1 || !result.Calls[0].IsError) {
			t.Fatalf("the turn's calls = %+v", result.Calls)
		}
	})

	shell := func(h harness.Harness, command string) harness.ToolCall {
		name, input := h.Naming().Shell(command)
		return h.Naming().Call(name, input, "")
	}

	t.Run("a refusal comes back with its reason", func(t *testing.T) {
		var seen harness.ToolCall
		refuse := GateFunc(func(_ context.Context, call harness.ToolCall) harness.Decision {
			seen = call
			return harness.Decision{Reason: "not this one"}
		})
		h := factory(t, options(t), refuse)
		decision, err := h.Probe(context.Background(), shell(h, "echo hi"))
		if err != nil {
			t.Fatal(err)
		}
		if decision.Allowed || decision.Reason != "not this one" {
			t.Fatalf("decision = %+v", decision)
		}
		if seen.Kind != harness.Shell || seen.Command != "echo hi" {
			t.Fatalf("the gate saw %+v", seen)
		}
	})

	t.Run("a command to run instead comes back", func(t *testing.T) {
		wrap := GateFunc(func(_ context.Context, call harness.ToolCall) harness.Decision {
			return harness.Decision{Allowed: true, Command: "sandboxed " + call.Command}
		})
		h := factory(t, options(t), wrap)
		decision, err := h.Probe(context.Background(), shell(h, "echo hi"))
		if err != nil {
			t.Fatal(err)
		}
		if !decision.Allowed || decision.Command != "sandboxed echo hi" {
			t.Fatalf("decision = %+v", decision)
		}
	})

	t.Run("an allowed call is allowed", func(t *testing.T) {
		h := factory(t, options(t), allow)
		decision, err := h.Probe(context.Background(), shell(h, "echo hi"))
		if err != nil || !decision.Allowed {
			t.Fatalf("decision = %+v, %v", decision, err)
		}
	})

	t.Run("an unreachable gate refuses", func(t *testing.T) {
		h := factory(t, options(t), nil)
		decision, err := h.Probe(context.Background(), shell(h, "echo hi"))
		if err == nil && decision.Allowed {
			t.Fatal("a call ran with no gate")
		}
	})

	t.Run("naming reads back its own names", func(t *testing.T) {
		h := factory(t, options(t), allow)
		naming := h.Naming()
		call := naming.Call(naming.Name("host", "send"), []byte(`{}`), "")
		if call.Kind != harness.Host || call.Server != "host" || call.Action != "send" {
			t.Fatalf("the host's send reads as %+v", call)
		}
		call = naming.Call(naming.Name("mail", "search"), []byte(`{}`), "")
		if call.Kind != harness.Connector || call.Server != "mail" || call.Action != "search" {
			t.Fatalf("a connector's tool reads as %+v", call)
		}
		if call := shell(h, "ls"); call.Kind != harness.Shell || call.Command != "ls" {
			t.Fatalf("a shell call reads as %+v", call)
		}
	})
}
