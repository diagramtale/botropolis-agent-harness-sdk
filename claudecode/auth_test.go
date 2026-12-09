package claudecode_test

import (
	"os"
	"path/filepath"
	"testing"

	claude "github.com/diagramtale/botropolis-agent-harness-sdk/claudecode"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

func hostTools() harness.MCPServer {
	return harness.MCPServer{Name: "testhost", Command: []string{"/bin/testhost", "mcp"}}
}

func newHarness(t *testing.T, options harness.Options, config claude.Config) *claude.Harness {
	t.Helper()
	if config.Hook == nil {
		config.Hook = []string{"/bin/claude-harness", "hook"}
	}
	if options.Home == "" {
		options.Home = t.TempDir()
	}
	if options.WorkDir == "" {
		options.WorkDir = t.TempDir()
	}
	options.HostTools = hostTools()
	h, err := claude.New(options, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

// Auth names the sign-in, or gives the line saying how to sign in.
func TestAuthNamesTheSignIn(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	token := ""
	h := newHarness(t, harness.Options{}, claude.Config{Token: func() (string, error) { return token, nil }, SignIn: "Claude isn't signed in: run `claude-harness login`."})
	if got := h.Auth(); got.SignedIn || got.SignIn != "Claude isn't signed in: run `claude-harness login`." {
		t.Fatalf("no sign-in: %+v", got)
	}
	_ = os.MkdirAll(h.ConfigDir, 0o700)
	_ = os.WriteFile(filepath.Join(h.ConfigDir, ".claude.json"), []byte(`{"oauthAccount":{"emailAddress":"owner@example.com"}}`), 0o600)
	if got := h.Auth(); !got.SignedIn || got.Who != "owner@example.com (claude.ai login)" {
		t.Fatalf("own login: %+v", got)
	}
	token = "sk-ant-oat01-token"
	if got := h.Auth(); !got.SignedIn || got.Who != "a long-lived Claude token" {
		t.Fatalf("token: %+v", got)
	}
	if got := newHarness(t, harness.Options{}, claude.Config{}).Auth(); got.SignedIn || got.SignIn != "Claude isn't signed in." {
		t.Fatalf("the default line: %+v", got)
	}
}

// A host asking for connectors prefers the configuration's own login,
// which brings them, to the token.
func TestConnectorsPreferOwnLogin(t *testing.T) {
	token := func() (string, error) { return "", nil }
	if h := newHarness(t, harness.Options{Connectors: true}, claude.Config{Token: token}); !h.PreferOwnLogin || h.Token == nil {
		t.Fatalf("launcher = %+v", h.Launcher)
	}
	if h := newHarness(t, harness.Options{}, claude.Config{Token: token}); h.PreferOwnLogin || h.Token == nil {
		t.Fatalf("launcher = %+v", h.Launcher)
	}
}

// Claude Code's configuration is Config.ConfigDir, such as a profile's,
// or else <home>/claude, so a host keeps its login and conversation.
func TestTheConfigurationFolder(t *testing.T) {
	home := t.TempDir()
	h := newHarness(t, harness.Options{Home: home, WorkDir: filepath.Join(home, "work")}, claude.Config{})
	if h.ConfigDir != filepath.Join(home, "claude") || claude.Folder(home) != h.ConfigDir || h.WorkDir != filepath.Join(home, "work") {
		t.Fatalf("config %s, work %s", h.ConfigDir, h.WorkDir)
	}
	profile := filepath.Join(t.TempDir(), "profiles", "ke", "claude")
	if h := newHarness(t, harness.Options{Home: home}, claude.Config{ConfigDir: profile}); h.ConfigDir != profile {
		t.Fatalf("config %s, want %s", h.ConfigDir, profile)
	}
}

// Every tool call goes through the gate: no harness without a hook, and
// the hook's socket is kept from shell commands.
func TestNoHarnessWithoutAGate(t *testing.T) {
	_, err := claude.New(harness.Options{Home: t.TempDir(), HostTools: hostTools()}, claude.Config{})
	if err == nil {
		t.Fatal("made with no hook")
	}
	h := newHarness(t, harness.Options{}, claude.Config{})
	unset := h.Protected().Unset
	for _, name := range []string{claude.GateSocketEnv, claude.GatePIDEnv, "CLAUDE_CODE_OAUTH_TOKEN"} {
		found := false
		for _, u := range unset {
			found = found || u == name
		}
		if !found {
			t.Errorf("%s is not unset for shell commands: %v", name, unset)
		}
	}
}

// No shell command may run Claude Code, wherever it is installed, nor the
// hook's program: each by its path, its real path, and Claude Code's
// folder of versions.
func TestTheHarnessProgramsAreNotRun(t *testing.T) {
	dir := t.TempDir()
	versions := filepath.Join(dir, "share", "claude", "versions")
	if err := os.MkdirAll(versions, 0o700); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(versions, "2.1.0")
	if err := os.WriteFile(real, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(dir, "claude")
	if err := os.Symlink(real, program); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(dir, "claude-harness")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, harness.Options{}, claude.Config{Program: program, Hook: []string{hook, "hook"}})
	noExec := h.Protected().NoExec
	for _, want := range []string{program, versions, hook} {
		found := false
		for _, p := range noExec {
			resolved, _ := filepath.EvalSymlinks(p)
			wantResolved, _ := filepath.EvalSymlinks(want)
			found = found || p == want || resolved == wantResolved
		}
		if !found {
			t.Errorf("%s may be run: NoExec = %v", want, noExec)
		}
	}
}
