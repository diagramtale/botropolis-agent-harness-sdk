package opencode

import (
	"encoding/json"
	"strings"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/mcpgate"
)

// ShellServer is the name of the harness's own MCP server, whose one tool
// (mcpgate.ShellAction) runs a shell command: OpenCode's own shell is off.
const ShellServer = "local"

// ServerPrefix starts the name the harness gives each MCP server in
// OpenCode's configuration, and so each of its tools': none of
// OpenCode's own tools starts with it, so turning a server's tools on
// (mcp-<server>_*) can't turn one of OpenCode's own back on.
const ServerPrefix = "mcp-"

// Naming is how OpenCode names an MCP server's tools,
// mcp-<server>_<action>. A server's name holds no '_' (New refuses one
// that does), so the first '_' ends it. HostServer is the host's MCP server, whose tools are the
// host's own (harness.Host); ShellServer's one tool is the shell; any
// other server's are connectors. OpenCode's own tools, which a turn
// never has, are harness.Other.
type Naming struct {
	HostServer string
}

// Call is the gate's view of a call OpenCode makes.
func (n Naming) Call(name string, input json.RawMessage, cwd string) harness.ToolCall {
	call := harness.ToolCall{Name: name, Input: input, Cwd: cwd}
	server, action, ok := SplitTool(name)
	if !ok {
		call.Kind = harness.Other
		return call
	}
	switch {
	case server == ShellServer && action == mcpgate.ShellAction:
		var fields struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(input, &fields)
		call.Kind, call.Command = harness.Shell, fields.Command
	case server == n.HostServer:
		call.Kind, call.Server, call.Action = harness.Host, server, action
	default:
		call.Kind, call.Server, call.Action = harness.Connector, server, action
		call.Title = strings.ReplaceAll(server, "-", " ")
	}
	return call
}

// Name is mcp-<server>_<action>.
func (Naming) Name(server string, action string) string {
	return ServerPrefix + server + "_" + action
}

// Shell is a call of ShellServer's shell.
func (n Naming) Shell(command string) (string, json.RawMessage) {
	input, _ := json.Marshal(map[string]string{"command": command})
	return n.Name(ShellServer, mcpgate.ShellAction), input
}

// SplitTool splits an MCP tool's name, mcp-<server>_<action>, into its
// server and action; ok is false for any other name, such as OpenCode's
// own "shell" or "apply_patch".
func SplitTool(tool string) (server string, action string, ok bool) {
	rest, ok := strings.CutPrefix(tool, ServerPrefix)
	if !ok {
		return "", "", false
	}
	server, action, ok = strings.Cut(rest, "_")
	if !ok || server == "" || action == "" {
		return "", "", false
	}
	return server, action, true
}
