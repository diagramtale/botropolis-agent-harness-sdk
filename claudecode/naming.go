package claudecode

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// Naming is how Claude Code names its tools: its built-in tools by name
// (Bash, Read, Write…), and an MCP server's as mcp__<server>__<action>.
// HostServer is the name of the host's MCP server, whose tools are the
// host's own (harness.Host); every other server's are connectors.
type Naming struct {
	HostServer string
}

// kinds are Claude Code's built-in tools that are not shell calls, by kind.
// A built-in tool not here whose input has a string command (Bash,
// Monitor) is a shell call; any other is harness.Other.
var kinds = map[string]harness.Kind{
	"Read":         harness.Read,
	"NotebookRead": harness.Read,
	"Grep":         harness.Search,
	"Glob":         harness.Search,
	"LS":           harness.Search,
	"Write":        harness.Write,
	"NotebookEdit": harness.Write,
	"Edit":         harness.Edit,
	"MultiEdit":    harness.Edit,
	"WebFetch":     harness.Fetch,
	"WebSearch":    harness.Fetch,
	"Task":         harness.Delegate,
	"Agent":        harness.Delegate,
	"ToolSearch":   harness.Schema,
}

// pathKeys are the input fields Claude Code's tools name a path in.
var pathKeys = []string{"file_path", "path", "notebook_path"}

// Call is the gate's view of a call Claude Code makes.
func (n Naming) Call(name string, input json.RawMessage, cwd string) harness.ToolCall {
	call := harness.ToolCall{Name: name, Input: input, Cwd: cwd}
	var fields map[string]any
	_ = json.Unmarshal(input, &fields)
	for _, key := range pathKeys {
		if value, ok := fields[key].(string); ok && value != "" {
			call.Paths = append(call.Paths, value)
		}
	}
	if server, action, ok := SplitTool(name); ok {
		call.Kind, call.Server, call.Action = harness.Connector, server, action
		if server == n.HostServer {
			call.Kind = harness.Host
		} else {
			call.Title = Title(server)
		}
		return call
	}
	if kind, ok := kinds[name]; ok {
		call.Kind = kind
		if name == "Glob" {
			call.Pattern, _ = fields["pattern"].(string)
		}
		if kind == harness.Write || kind == harness.Edit {
			call.Content = contentAfter(name, kind, call.Paths, cwd, fields)
		}
		return call
	}
	if command, ok := fields["command"].(string); ok {
		call.Kind, call.Command = harness.Shell, command
		return call
	}
	call.Kind = harness.Other
	return call
}

// contentAfter is what the file a Write or Edit call names would hold
// once it ran: Write's content, or the file as it is now with Edit's or
// MultiEdit's replacements applied. It is nil for NotebookEdit, whose cell
// edit leaves a whole notebook this does not work out, and for an input it
// cannot read: one naming no single file, holding the fields of more than
// one tool, or an edit of a file it cannot read.
func contentAfter(name string, kind harness.Kind, paths []string, cwd string, fields map[string]any) *string {
	if len(paths) != 1 || name == "NotebookEdit" {
		return nil
	}
	_, content := fields["content"]
	_, source := fields["new_source"]
	_, many := fields["edits"]
	_, one := fields["new_string"]
	present := 0
	for _, p := range []bool{content, source, many, one} {
		if p {
			present++
		}
	}
	if present > 1 {
		return nil
	}
	if kind == harness.Write {
		text, ok := fields["content"].(string)
		if !ok {
			return nil
		}
		return &text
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
	if many {
		list, ok := fields["edits"].([]any)
		if !ok {
			return nil
		}
		edits = list
	}
	for _, e := range edits {
		edit, ok := e.(map[string]any)
		if !ok {
			return nil
		}
		oldText, _ := edit["old_string"].(string)
		newText, ok := edit["new_string"].(string)
		if !ok {
			return nil
		}
		if all, _ := edit["replace_all"].(bool); all {
			after = strings.ReplaceAll(after, oldText, newText)
		} else {
			after = strings.Replace(after, oldText, newText, 1)
		}
	}
	return &after
}

// Name is mcp__<server>__<action>.
func (Naming) Name(server string, action string) string {
	return "mcp__" + server + "__" + action
}

// Shell is a Bash call.
func (Naming) Shell(command string) (string, json.RawMessage) {
	input, _ := json.Marshal(map[string]string{"command": command})
	return "Bash", input
}

// SplitTool splits an MCP tool's name, mcp__<server>__<action>, into its
// server and action; ok is false for a tool that is not an MCP tool.
func SplitTool(tool string) (server string, action string, ok bool) {
	rest, ok := strings.CutPrefix(tool, "mcp__")
	if !ok {
		return "", "", false
	}
	if i := strings.Index(rest, "__"); i >= 0 {
		server = rest[:i]
	}
	return server, tool[strings.LastIndex(tool, "__")+2:], true
}

// Title is an MCP server's name in words: a claude.ai connector's without
// its claude_ai_ prefix, or the hex suffix a connector added twice gets
// (Gmail_64f09809), and with spaces for underscores.
func Title(server string) string {
	connector := strings.TrimPrefix(server, "claude_ai_")
	if i := strings.LastIndex(connector, "_"); i > 0 && len(connector)-i > 6 && !strings.ContainsFunc(connector[i+1:], func(r rune) bool { return !unicode.Is(unicode.ASCII_Hex_Digit, r) }) {
		connector = connector[:i]
	}
	return strings.ReplaceAll(connector, "_", " ")
}
