package structure_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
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

// The packages stay apart. harness imports only the standard library;
// claudecode imports only harness and the standard library; and nothing
// here imports anything outside this module and the standard library, so
// no bot runtime and no bot is a dependency of the SDK.
func TestThePackagesStayApart(t *testing.T) {
	for _, p := range packages(t) {
		code := p.Imports
		all := append(append(append([]string{}, p.Imports...), p.TestImports...), p.XTestImports...)
		for _, imported := range all {
			if strings.Contains(strings.Split(imported, "/")[0], ".") && imported != module && !strings.HasPrefix(imported, module+"/") {
				t.Errorf("%s imports %s: only this module and the standard library", p.ImportPath, imported)
			}
		}
		switch {
		case p.ImportPath == module+"/harness":
			for _, imported := range code {
				if strings.Contains(strings.Split(imported, "/")[0], ".") {
					t.Errorf("harness imports %s: only the standard library", imported)
				}
			}
		case under(p.ImportPath, "claudecode"):
			for _, imported := range code {
				if strings.HasPrefix(imported, module+"/") && !under(imported, "harness") && !under(imported, "claudecode") {
					t.Errorf("%s imports %s: Claude Code's harness knows only the contract", p.ImportPath, imported)
				}
			}
		}
	}
}

// Outside claudecode, no Go code mentions Claude Code's formats: its
// hook's input and output, its MCP tool names, its environment.
func TestClaudeCodesFormatsStayInClaudecode(t *testing.T) {
	formats := []string{"mcp__", "PreToolUse", "tool_name", "tool_input", "hookSpecificOutput", "CLAUDE_"}
	for _, p := range packages(t) {
		if under(p.ImportPath, "claudecode") {
			continue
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
	for _, name := range []string{"Harness", "Turn", "Result", "Answer", "Call", "Usage", "Steering", "Kind", "ToolCall", "Gate", "Decision", "Naming", "Options", "MCPServer", "Agent", "Capabilities", "Auth", "Protected", "HookFunc", "PromptID"} {
		if !declared[name] {
			t.Errorf("harness does not declare %s", name)
		}
	}
}
