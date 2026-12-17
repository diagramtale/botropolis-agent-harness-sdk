package structure_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const module = "github.com/diagramtale/botropolis-agent-harness-sdk"

// listed is one package as `go list -json` prints it.
type listed struct {
	ImportPath   string
	Dir          string
	GoFiles      []string
	Imports      []string
	TestImports  []string
	XTestImports []string
	Standard     bool
}

func packages(t *testing.T) []listed {
	t.Helper()
	out, err := exec.Command("go", "list", "-json", "./...").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	var all []listed
	decoder := json.NewDecoder(strings.NewReader(string(out)))
	for decoder.More() {
		var p listed
		if err := decoder.Decode(&p); err != nil {
			t.Fatal(err)
		}
		all = append(all, p)
	}
	return all
}

func under(path string, root string) bool {
	return path == module+"/"+root || strings.HasPrefix(path, module+"/"+root+"/")
}

// The packages stay apart. Nothing here imports anything outside this
// module and the standard library, so no host is a dependency of the SDK;
// harness imports only the standard library; harness/wire and
// harness/harnesstest only the contract; claudecode only the contract and
// itself; and only cmd/ puts them together.
func TestThePackagesStayApart(t *testing.T) {
	for _, p := range packages(t) {
		code := p.Imports
		all := append(append(append([]string{}, p.Imports...), p.TestImports...), p.XTestImports...)
		for _, imported := range all {
			if strings.Contains(strings.Split(imported, "/")[0], ".") && imported != module && !strings.HasPrefix(imported, module+"/") {
				t.Errorf("%s imports %s: only this module and the standard library", p.ImportPath, imported)
			}
		}
		var may []string
		switch {
		case p.ImportPath == module+"/harness":
			may = nil
		case under(p.ImportPath, "harness"):
			may = []string{"harness"}
		case under(p.ImportPath, "claudecode"):
			may = []string{"harness", "claudecode"}
		case under(p.ImportPath, "codex"):
			may = []string{"harness", "harness/mcpgate", "codex"}
		case under(p.ImportPath, "opencode"):
			may = []string{"harness", "harness/mcpgate", "opencode"}
		default:
			continue
		}
		for _, imported := range code {
			if !strings.HasPrefix(imported, module+"/") {
				continue
			}
			ok := imported == module+"/harness" && len(may) > 0
			for _, root := range may {
				if root != "harness" && under(imported, root) {
					ok = true
				}
			}
			if !ok {
				t.Errorf("%s imports %s: it knows only the contract", p.ImportPath, imported)
			}
		}
	}
}

// The SDK knows no host: its Go code, tests aside, never says bot,
// Botropolis or runtime (the module's own path aside), and imports no
// package named runtime.
func TestTheSDKKnowsNoHost(t *testing.T) {
	words := regexp.MustCompile(`(?i)\b(bots?|runtimes?)\b|botropolis`)
	for _, p := range packages(t) {
		for _, file := range p.GoFiles {
			data, err := os.ReadFile(filepath.Join(p.Dir, file))
			if err != nil {
				t.Fatal(err)
			}
			text := strings.ReplaceAll(string(data), module, "")
			for i, line := range strings.Split(text, "\n") {
				if word := words.FindString(line); word != "" {
					t.Errorf("%s:%d says %q: the SDK serves any host", filepath.Join(p.ImportPath, file), i+1, word)
				}
			}
		}
	}
}

// The SDK is public: nothing in it, docs and tests included, names a
// private repository, host or note.
func TestNothingPrivate(t *testing.T) {
	out, err := exec.Command("git", "ls-files").Output()
	if err != nil {
		t.Skipf("git ls-files: %v", err)
	}
	private := regexp.MustCompile(`(?i)wrapper-bots|bot-dev-sdk|botdevteam|devteam|life-admin|bill-splitter|inbox-listener|price-watcher|budgeting|harness-contract-design|\btask \d+|§`)
	for _, file := range strings.Fields(string(out)) {
		if file == "structure_test.go" {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(data), "\n") {
			if found := private.FindString(line); found != "" {
				t.Errorf("%s:%d names %q, which is private", file, i+1, found)
			}
		}
	}
}

// Outside Claude Code's harness (claudecode and its program,
// cmd/claude-harness), no Go code mentions Claude Code's formats: its
// hook's input and output, its MCP tool names, its environment. Codex's
// harness (codex, cmd/codex-harness, internal/codexstandin) shares its hook's and its tools'
// formats, as Codex took them, and so may name them, but not its
// environment. OpenCode's harness (opencode, cmd/opencode-harness,
// internal/opencodestandin) names one variable of OpenCode's that turns
// Claude Code's files off, OPENCODE_DISABLE_CLAUDE_CODE, and none of
// Claude Code's formats.
func TestClaudeCodesFormatsStayInClaudecode(t *testing.T) {
	formats := []string{"mcp__", "PreToolUse", "tool_name", "tool_input", "hookSpecificOutput", "CLAUDE_"}
	for _, p := range packages(t) {
		if under(p.ImportPath, "claudecode") || under(p.ImportPath, "cmd/claude-harness") {
			continue
		}
		formats := formats
		if under(p.ImportPath, "codex") || under(p.ImportPath, "cmd/codex-harness") || under(p.ImportPath, "internal/codexstandin") {
			formats = []string{"CLAUDE_"}
		}
		if under(p.ImportPath, "opencode") || under(p.ImportPath, "cmd/opencode-harness") || under(p.ImportPath, "internal/opencodestandin") {
			formats = []string{"mcp__", "PreToolUse", "tool_name", "tool_input", "hookSpecificOutput"}
		}
		for _, file := range p.GoFiles {
			data, err := os.ReadFile(filepath.Join(p.Dir, file))
			if err != nil {
				t.Fatal(err)
			}
			for _, format := range formats {
				if strings.Contains(string(data), format) {
					t.Errorf("%s mentions %s, Claude Code's: keep it in claudecode", filepath.Join(p.ImportPath, file), format)
				}
			}
		}
	}
}

// The contract declares its types, and every exported
// name of harness has a doc comment.
func TestTheContract(t *testing.T) {
	set := token.NewFileSet()
	files, err := filepath.Glob("harness/*.go")
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(set, path, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Name.IsExported() && d.Doc == nil {
					t.Errorf("%s: %s has no doc comment", set.Position(d.Pos()), d.Name.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						declared[s.Name.Name] = true
						if s.Name.IsExported() && d.Doc == nil && s.Doc == nil {
							t.Errorf("%s: %s has no doc comment", set.Position(s.Pos()), s.Name.Name)
						}
					case *ast.ValueSpec:
						for _, name := range s.Names {
							declared[name.Name] = true
							if name.IsExported() && d.Doc == nil && s.Doc == nil {
								t.Errorf("%s: %s has no doc comment", set.Position(name.Pos()), name.Name)
							}
						}
					}
				}
			}
		}
	}
	for _, name := range []string{"Harness", "Turn", "Result", "Answer", "Call", "Usage", "Steering", "Kind", "ToolCall", "Gate", "Decision", "Naming", "Options", "MCPServer", "Agent", "Capabilities", "Auth", "Protected", "PromptID"} {
		if !declared[name] {
			t.Errorf("harness does not declare %s", name)
		}
	}
}
