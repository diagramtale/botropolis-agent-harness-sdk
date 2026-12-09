package claudecode_test

import (
	"os"
	"path/filepath"
	"testing"

	claude "github.com/diagramtale/botropolis-agent-harness-sdk/claudecode"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

func newHarness(t *testing.T, config claude.Config) claude.Harness {
	t.Helper()
	if config.Hook == nil {
		config.Hook = []string{"/bin/testbot", "gate"}
	}
	h, err := claude.New(harness.Options{Home: t.TempDir(), WorkDir: t.TempDir(), BotTools: harness.MCPServer{Name: "testbot", Command: []string{"/bin/testbot", "mcp"}}, Command: "mybot"}, config)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// A bot's status names its sign-in, or says
// in one line which command signs it in.
func TestAuthNamesTheSignIn(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	token := ""
	h := newHarness(t, claude.Config{Token: func() (string, error) { return token, nil }})
	if got := h.Auth(); got.SignedIn || got.SignIn != "Claude isn't signed in: run `mybot claude-setup` on this Mac." {
		t.Fatalf("no sign-in: %+v", got)
	}
	_ = os.MkdirAll(h.ConfigDir, 0o700)
	_ = os.WriteFile(filepath.Join(h.ConfigDir, ".claude.json"), []byte(`{"oauthAccount":{"emailAddress":"owner@example.com"}}`), 0o600)
	if got := h.Auth(); !got.SignedIn || got.Who != "owner@example.com (its own login)" {
		t.Fatalf("own login: %+v", got)
	}
	token = "sk-ant-oat01-mac"
	if got := h.Auth(); !got.SignedIn || got.Who != "this Mac's sign-in (claude-setup)" {
		t.Fatalf("token: %+v", got)
	}
}

// The bots with claude.ai connectors prefer
// their own login; every harness reads the Mac's token.
func TestConnectorsPreferOwnLogin(t *testing.T) {
	if h := newHarness(t, claude.Config{PreferOwnLogin: true}); !h.PreferOwnLogin || h.Token == nil {
		t.Fatalf("launcher = %+v", h.Launcher)
	}
	if h := newHarness(t, claude.Config{}); h.PreferOwnLogin || h.Token == nil {
		t.Fatalf("launcher = %+v", h.Launcher)
	}
}

// A bot's Claude configuration stays in its home, <home>/claude, so a
// running bot keeps its login and conversation.
func TestTheConfigurationStaysInTheBotsHome(t *testing.T) {
	home := t.TempDir()
	h, err := claude.New(harness.Options{Home: home, WorkDir: filepath.Join(home, "work"), BotTools: harness.MCPServer{Name: "testbot", Command: []string{"/bin/testbot", "mcp"}}}, claude.Config{Hook: []string{"/bin/testbot", "gate"}})
	if err != nil {
		t.Fatal(err)
	}
	if h.ConfigDir != filepath.Join(home, "claude") || claude.Folder(home) != h.ConfigDir || h.WorkDir != filepath.Join(home, "work") {
		t.Fatalf("config %s, work %s", h.ConfigDir, h.WorkDir)
	}
}

// Every tool call goes through the gate: no harness without a hook.
func TestNoHarnessWithoutAGate(t *testing.T) {
	_, err := claude.New(harness.Options{Home: t.TempDir(), BotTools: harness.MCPServer{Name: "testbot", Command: []string{"/bin/testbot", "mcp"}}}, claude.Config{})
	if err == nil {
		t.Fatal("made with no gate hook")
	}
}
