package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/harnesstest"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/wire"
	"github.com/diagramtale/botropolis-agent-harness-sdk/internal/codexstandin"
)

// mainEnv, set, makes this test binary codex-harness itself, and, started
// as `exec`, the stand-in codex.
const mainEnv = "CODEX_HARNESS_TEST_MAIN"

func TestMain(m *testing.M) {
	if _, ok := os.LookupEnv(mainEnv); ok {
		if len(os.Args) > 1 && os.Args[1] == "exec" {
			os.Exit(codexstandin.Codex(os.Args[2:], os.Stdin, os.Stdout))
		}
		os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// codex-harness serve keeps the harness contract over the pipe: a host
// starts it, and its stand-in codex's servers, codex-harness mcp-shell
// behind codex-harness hook, reach the host's gate.
func TestServeConforms(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	harnesstest.Conformance(t, func(t *testing.T, options harness.Options, gate harness.Gate) harness.Harness {
		options.Gate = gate
		// The servers Codex starts have only the variables it hands on:
		// the host's among them.
		options.Env = append(options.Env, mainEnv+"=1")
		var stderr bytes.Buffer
		c, err := wire.Start(context.Background(), wire.Launcher{
			Command: []string{self, "serve", "--profile", "test", "--codex", self},
			Env:     []string{mainEnv + "=1", HomeEnv + "=" + t.TempDir()},
			Stderr:  &stderr,
		}, options)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	})
}

func runMain(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// A profile keeps its sign-in in its own folder, and status names the
// command that signs it in.
func TestProfiles(t *testing.T) {
	t.Setenv(HomeEnv, t.TempDir())
	t.Setenv("HOME", t.TempDir())
	code, out, _ := runMain(t, "status", "--profile", "ke")
	if code != 1 || !strings.Contains(out, "codex-harness login --profile ke") {
		t.Fatalf("signed out: %d %q", code, out)
	}
	if code, _, errOut := runMain(t, "status", "--profile", "../x"); code == 0 || !strings.Contains(errOut, "not a profile name") {
		t.Fatalf("a path as a profile: %d %q", code, errOut)
	}
}
