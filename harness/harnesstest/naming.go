// Package harnesstest is for testing with the harness contract: a fake
// harness for the runtime's and bots' tests (Fake), a naming of tools by
// their kinds (Naming), and the conformance suite every harness passes
// (Conformance).
package harnesstest

import (
	"encoding/json"
	"strings"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// Naming names tools by what they do, for tests that judge calls without
// any real harness's names: a built-in tool is named by its kind ("shell",
// "read", "search", "write", "edit", "fetch", "delegate", "schema"), and
// an MCP server's tool as <server>/<action>. A shell call's input has its
// "command"; any call's "path" is a path it names, and a search's
// "pattern" is its glob. BotServer is the runtime's MCP server's name.
type Naming struct {
	BotServer string
}

var _ harness.Naming = Naming{}

// Call is the gate's view of a call by these names.
func (n Naming) Call(name string, input json.RawMessage, cwd string) harness.ToolCall {
	call := harness.ToolCall{Name: name, Input: input, Cwd: cwd}
	var fields map[string]any
	_ = json.Unmarshal(input, &fields)
	if path, ok := fields["path"].(string); ok && path != "" {
		call.Paths = []string{path}
	}
	if server, action, ok := strings.Cut(name, "/"); ok {
		call.Kind, call.Server, call.Action = harness.Connector, server, action
		if server == n.BotServer {
			call.Kind = harness.Bot
		}
		call.Title = strings.ReplaceAll(server, "_", " ")
		return call
	}
	switch kind := harness.Kind(name); kind {
	case harness.Shell:
		call.Kind = kind
		call.Command, _ = fields["command"].(string)
	case harness.Search:
		call.Kind = kind
		call.Pattern, _ = fields["pattern"].(string)
	case harness.Read, harness.Write, harness.Edit, harness.Fetch, harness.Delegate, harness.Schema:
		call.Kind = kind
	default:
		call.Kind = harness.Other
	}
	return call
}

// Name is <server>/<action>.
func (Naming) Name(server string, action string) string { return server + "/" + action }

// Shell is a "shell" call.
func (Naming) Shell(command string) (string, json.RawMessage) {
	input, _ := json.Marshal(map[string]string{"command": command})
	return "shell", input
}

// Input is a JSON object of key, value pairs, for a call's input.
func Input(pairs ...string) json.RawMessage {
	fields := map[string]string{}
	for i := 0; i+1 < len(pairs); i += 2 {
		fields[pairs[i]] = pairs[i+1]
	}
	data, _ := json.Marshal(fields)
	return data
}
