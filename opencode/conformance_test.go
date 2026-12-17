package opencode_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/harnesstest"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/mcpgate"
	"github.com/diagramtale/botropolis-agent-harness-sdk/internal/opencodestandin"
	"github.com/diagramtale/botropolis-agent-harness-sdk/opencode"
)

// testEnv, set, makes this test binary the stand-in opencode when started
// with `run` or `auth`, and the harness's program (Config.Self) when
// started with one of its commands.
const testEnv = "OPENCODE_TEST"

func TestMain(m *testing.M) {
	if os.Getenv(testEnv) != "" && len(os.Args) > 1 {
		switch os.Args[1] {
		case "run":
			os.Exit(opencodestandin.Run(os.Args[2:], os.Stdin, os.Stdout))
		case "auth":
			os.Exit(opencodestandin.Auth(os.Args[2:], os.Stdout))
		case "--version":
			fmt.Println("opencode v9.9.9")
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

// standIn is the harness over the stand-in opencode, its gate gate.
func standIn(t *testing.T, options harness.Options, gate harness.Gate) *opencode.Harness {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	options.Gate = gate
	t.Setenv(testEnv, "1")
	h, err := opencode.New(options, opencode.Config{Program: exe, Self: []string{exe}, Data: t.TempDir(), InstallDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func TestOpenCodeConforms(t *testing.T) {
	harnesstest.Conformance(t, func(t *testing.T, options harness.Options, gate harness.Gate) harness.Harness {
		return standIn(t, options, gate)
	})
}
