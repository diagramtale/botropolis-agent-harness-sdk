package claudecode_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	claude "github.com/diagramtale/botropolis-agent-harness-sdk/claudecode"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// Each Claude Code tool the gate or a policy judges maps to its kind,
// with the command, paths and pattern its input holds; an unknown tool is
// harness.Other.
func TestClaudeCodesToolsMapToKinds(t *testing.T) {
	naming := claude.Naming{HostServer: "testbot"}
	for _, c := range []struct {
		name, input string
		want        harness.ToolCall
	}{
		{"Bash", `{"command":"ls -la"}`, harness.ToolCall{Kind: harness.Shell, Command: "ls -la"}},
		{"Monitor", `{"command":"tail -f log"}`, harness.ToolCall{Kind: harness.Shell, Command: "tail -f log"}},
		{"Read", `{"file_path":"/a/b"}`, harness.ToolCall{Kind: harness.Read, Paths: []string{"/a/b"}}},
		{"NotebookRead", `{"notebook_path":"n.ipynb"}`, harness.ToolCall{Kind: harness.Read, Paths: []string{"n.ipynb"}}},
		{"Grep", `{"pattern":"x","path":"src"}`, harness.ToolCall{Kind: harness.Search, Paths: []string{"src"}}},
		{"Glob", `{"pattern":"**/*.go","path":"src"}`, harness.ToolCall{Kind: harness.Search, Paths: []string{"src"}, Pattern: "**/*.go"}},
		{"LS", `{"path":"/tmp"}`, harness.ToolCall{Kind: harness.Search, Paths: []string{"/tmp"}}},
		{"Write", `{"file_path":"f","content":"x"}`, harness.ToolCall{Kind: harness.Write, Paths: []string{"f"}}},
		{"NotebookEdit", `{"notebook_path":"n.ipynb"}`, harness.ToolCall{Kind: harness.Write, Paths: []string{"n.ipynb"}}},
		{"Edit", `{"file_path":"f"}`, harness.ToolCall{Kind: harness.Edit, Paths: []string{"f"}}},
		{"MultiEdit", `{"file_path":"f"}`, harness.ToolCall{Kind: harness.Edit, Paths: []string{"f"}}},
		{"WebFetch", `{"url":"https://example.com"}`, harness.ToolCall{Kind: harness.Fetch}},
		{"WebSearch", `{"query":"x"}`, harness.ToolCall{Kind: harness.Fetch}},
		{"Task", `{"prompt":"x"}`, harness.ToolCall{Kind: harness.Delegate}},
		{"Agent", `{"prompt":"x"}`, harness.ToolCall{Kind: harness.Delegate}},
		{"ToolSearch", `{"query":"select:x"}`, harness.ToolCall{Kind: harness.Schema}},
		{"mcp__testbot__send", `{"text":"hi"}`, harness.ToolCall{Kind: harness.Host, Server: "testbot", Action: "send"}},
		{"mcp__claude_ai_Gmail__search_threads", `{"query":"q"}`, harness.ToolCall{Kind: harness.Connector, Server: "claude_ai_Gmail", Action: "search_threads", Title: "Gmail"}},
		{"mcp__claude_ai_Gmail_64f09809__reply", `{}`, harness.ToolCall{Kind: harness.Connector, Server: "claude_ai_Gmail_64f09809", Action: "reply", Title: "Gmail"}},
		{"mcp__claude_ai_Google_Calendar__create_event", `{}`, harness.ToolCall{Kind: harness.Connector, Server: "claude_ai_Google_Calendar", Action: "create_event", Title: "Google Calendar"}},
		// A connector's input with a command runs no shell here.
		{"mcp__acme__run", `{"command":"rm -rf /"}`, harness.ToolCall{Kind: harness.Connector, Server: "acme", Action: "run", Title: "acme"}},
		{"Mystery", `{"x":1}`, harness.ToolCall{Kind: harness.Other}},
	} {
		got := naming.Call(c.name, json.RawMessage(c.input), "/work")
		want := c.want
		want.Name, want.Input, want.Cwd = c.name, json.RawMessage(c.input), "/work"
		if got.Name != want.Name || got.Kind != want.Kind || got.Command != want.Command || !slices.Equal(got.Paths, want.Paths) ||
			got.Pattern != want.Pattern || got.Server != want.Server || got.Action != want.Action || got.Title != want.Title || got.Cwd != want.Cwd || string(got.Input) != c.input {
			t.Errorf("%s: got %+v\nwant %+v", c.name, got, want)
		}
	}
}

func TestClaudeCodesNamesReadBack(t *testing.T) {
	naming := claude.Naming{HostServer: "testbot"}
	if got := naming.Name("testbot", "send"); got != "mcp__testbot__send" {
		t.Fatalf("Name = %q", got)
	}
	name, input := naming.Shell("ls")
	if name != "Bash" || string(input) != `{"command":"ls"}` {
		t.Fatalf("Shell = %s %s", name, input)
	}
}

// A write's or an edit's Content is what the file would hold once it ran;
// nil when the input can't say.
func TestClaudeCodesWritesSayWhatTheyLeave(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "notes.md")
	if err := os.WriteFile(file, []byte("a b a"), 0o600); err != nil {
		t.Fatal(err)
	}
	naming := claude.Naming{}
	for _, c := range []struct {
		tool, input string
		want        *string
	}{
		{"Write", `{"file_path":"` + file + `","content":"new"}`, ptr("new")},
		{"NotebookEdit", `{"notebook_path":"` + file + `","new_source":"cell"}`, ptr("cell")},
		{"Edit", `{"file_path":"` + file + `","old_string":"a","new_string":"c"}`, ptr("c b a")},
		{"Edit", `{"file_path":"notes.md","old_string":"a","new_string":"c","replace_all":true}`, ptr("c b c")},
		{"MultiEdit", `{"file_path":"` + file + `","edits":[{"old_string":"a","new_string":"c"},{"old_string":"b","new_string":"d"}]}`, ptr("c d a")},
		{"Edit", `{"file_path":"` + filepath.Join(dir, "new.md") + `","old_string":"","new_string":"x"}`, ptr("x")},
		{"Write", `{"file_path":"` + file + `","content":"x","new_string":"y"}`, nil},
		{"MultiEdit", `{"file_path":"` + file + `","edits":"a"}`, nil},
		{"Write", `{"file_path":"` + file + `"}`, nil},
	} {
		got := naming.Call(c.tool, json.RawMessage(c.input), dir).Content
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Errorf("%s %s: content %v, want %v", c.tool, c.input, deref(got), deref(c.want))
		}
	}
}

func ptr(s string) *string { return &s }

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}
