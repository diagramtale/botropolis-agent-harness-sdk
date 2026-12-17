package codex

import (
	"encoding/json"
	"io"
	"slices"
)

// hookInput is the part of Codex's PreToolUse hook input the hook reads.
type hookInput struct {
	Tool string `json:"tool_name"`
}

// RunHook is the hook Codex runs before each tool call, a second lock
// behind turning Codex's own tools off: it lets through the tools of the
// MCP servers named in servers, each of which is a proxy putting its
// calls to the gate itself (mcpgate), and denies any other, such as a
// tool of Codex's own that a newer Codex adds, or an MCP server of the
// person's own Codex configuration that no proxy stands before. It prints
// nothing to let a call through, and Codex's deny with the reason
// otherwise.
func RunHook(in io.Reader, out io.Writer, servers []string) error {
	var input hookInput
	data, err := io.ReadAll(in)
	if err == nil {
		err = json.Unmarshal(data, &input)
	}
	if err != nil || input.Tool == "" {
		return deny(out, "The gate could not read the tool call: refused.")
	}
	if server, _, ok := SplitTool(input.Tool); ok && slices.Contains(servers, server) {
		return nil
	}
	return deny(out, input.Tool+" is not one of the tools this agent may use here: refused.")
}

func deny(out io.Writer, reason string) error {
	return json.NewEncoder(out).Encode(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       "deny",
			"permissionDecisionReason": reason,
		},
	})
}
