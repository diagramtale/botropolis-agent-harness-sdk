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

// Naming is how OpenCode names an MCP server's tools, <server>_<action>.
// A server's name holds no '_' (New refuses one that does), so the first
// '_' ends it. HostServer is the host's MCP server, whose tools are the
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

// Name is <server>_<action>.
func (Naming) Name(server string, action string) string {
	return server + "_" + action
}

// Shell is a call of ShellServer's shell.
func (n Naming) Shell(command string) (string, json.RawMessage) {
	input, _ := json.Marshal(map[string]string{"command": command})
	return n.Name(ShellServer, mcpgate.ShellAction), input
}

// SplitTool splits an MCP tool's name, <server>_<action>, into its server
// and action; ok is false for a name with no '_', such as OpenCode's own
// "shell".
func SplitTool(tool string) (server string, action string, ok bool) {
	server, action, ok = strings.Cut(tool, "_")
	if !ok || server == "" || action == "" {
		return "", "", false
	}
	return server, action, true
}
