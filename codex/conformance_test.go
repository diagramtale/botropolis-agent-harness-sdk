package codex_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/diagramtale/botropolis-agent-harness-sdk/codex"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/harnesstest"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/mcpgate"
	"github.com/diagramtale/botropolis-agent-harness-sdk/internal/codexstandin"
)

// testEnv, set, makes this test binary the stand-in codex when started
// with `exec`, and the harness's program (Config.Self) when started with
// one of its commands.
const testEnv = "CODEX_TEST"

func TestMain(m *testing.M) {
	if os.Getenv(testEnv) != "" && len(os.Args) > 1 {
		switch os.Args[1] {
		case "exec":
			os.Exit(codexstandin.Codex(os.Args[2:], os.Stdin, os.Stdout))
		case "login":
			os.Exit(codexstandin.Login(os.Args[2:]))
		case "--version":
			fmt.Println("codex-cli 9.9.9")
			os.Exit(0)
		case "hook":
			if err := codex.RunHook(os.Stdin, os.Stdout, strings.Split(os.Args[3], ",")); err != nil {
				os.Exit(1)
			}
			os.Exit(0)
		case "mcp-shell":
			if err := mcpgate.Shell(context.Background(), os.Args[2], os.Stdin, os.Stdout); err != nil {
				os.Exit(1)
			}
			os.Exit(0)
		case "mcp-proxy":
			if err := mcpgate.Proxy(context.Background(), os.Args[2], os.Args[4:], os.Stdin, os.Stdout); err != nil {
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

// standIn is the harness over the stand-in codex, its gate gate.
func standIn(t *testing.T, options harness.Options, gate harness.Gate) *codex.Harness {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	options.Gate = gate
	options.Env = append(options.Env, testEnv+"=1")
	t.Setenv(testEnv, "1")
	h, err := codex.New(options, codex.Config{Program: exe, Self: []string{exe}, CodexHome: t.TempDir(), InstallDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func TestCodexConforms(t *testing.T) {
	harnesstest.Conformance(t, func(t *testing.T, options harness.Options, gate harness.Gate) harness.Harness {
		return standIn(t, options, gate)
	})
}
