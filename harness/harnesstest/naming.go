// Package harnesstest is for testing with the harness contract: a fake
// harness for hosts' tests (Fake), a naming of tools by
// their kinds (Naming), and the conformance suite every harness passes
// (Conformance).
package harnesstest

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// Naming names tools by what they do, for tests that judge calls without
// any real harness's names: a built-in tool is named by its kind ("shell",
// "read", "search", "write", "edit", "fetch", "delegate", "schema"), and
// an MCP server's tool as <server>/<action>. A shell call's input has its
// "command"; any call's "path" is a path it names, and a search's
// "pattern" is its glob. A write's "content" is what it writes; an edit
// replaces "old" by "new" in the file once, or every time with "all", or
// makes each such edit of its "edits" in turn. HostServer is the host's
// MCP server's name.
type Naming struct {
	HostServer string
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
		if server == n.HostServer {
			call.Kind = harness.Host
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
	case harness.Write:
		call.Kind = kind
		if text, ok := fields["content"].(string); ok && len(call.Paths) == 1 {
			call.Content = &text
		}
	case harness.Edit:
		call.Kind = kind
		call.Content = edited(call.Paths, cwd, fields)
	case harness.Read, harness.Fetch, harness.Delegate, harness.Schema:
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

// edited is the file an edit names, as it is now, with the edit applied;
// nil when it can't be read.
func edited(paths []string, cwd string, fields map[string]any) *string {
	if len(paths) != 1 {
		return nil
	}
	path := paths[0]
	if !filepath.IsAbs(path) && cwd != "" {
		path = filepath.Join(cwd, path)
	}
	current, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	after := string(current)
	edits := []any{fields}
	if list, ok := fields["edits"]; ok {
		if edits, ok = list.([]any); !ok {
			return nil
		}
	}
	for _, e := range edits {
		edit, ok := e.(map[string]any)
		if !ok {
			return nil
		}
		oldText, _ := edit["old"].(string)
		newText, ok := edit["new"].(string)
		if !ok {
			return nil
		}
		if all, _ := edit["all"].(bool); all {
			after = strings.ReplaceAll(after, oldText, newText)
		} else {
			after = strings.Replace(after, oldText, newText, 1)
		}
	}
	return &after
}
