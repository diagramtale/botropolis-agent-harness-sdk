package claudecode_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	claude "github.com/diagramtale/botropolis-agent-harness-sdk/claudecode"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// The Mac's one Claude sign-in.

func signIn(t *testing.T, l claude.Launcher) {
	t.Helper()
	_ = os.MkdirAll(l.ConfigDir, 0o700)
	if err := os.WriteFile(filepath.Join(l.ConfigDir, ".claude.json"), []byte(`{"oauthAccount":{"emailAddress":"owner@example.com"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func turnToken(t *testing.T, l claude.Launcher, folder string) string {
	t.Helper()
	result, err := l.Run(context.Background(), harness.Turn{Prompt: "hi", Fresh: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(result.Text, l.ConfigDir+"|") {
		t.Fatalf("CLAUDE_CONFIG_DIR not the bot's: %q", result.Text)
	}
	got, _ := os.ReadFile(filepath.Join(folder, "token"))
	return string(got)
}

// A turn runs with the token, its config dir still the bot's.
func TestTokenInTurnEnv(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	l, folder := launcher(t)
	l.Token = func() (string, error) { return "sk-ant-oat01-mac", nil }
	if got := turnToken(t, l, folder); got != "sk-ant-oat01-mac" {
		t.Fatalf("token = %q", got)
	}
	if !l.SignedIn() {
		t.Fatal("not signed in with the token")
	}
}

// The token is read before each turn, so one set while the bot runs
// is used from its next turn.
func TestTokenReadEachTurn(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	l, folder := launcher(t)
	token := ""
	l.Token = func() (string, error) { return token, nil }
	if got := turnToken(t, l, folder); got != "" {
		t.Fatalf("token = %q before one was set", got)
	}
	token = "sk-ant-oat01-later"
	if got := turnToken(t, l, folder); got != "sk-ant-oat01-later" {
		t.Fatalf("token = %q after it was set", got)
	}
}

// With no token, the bot's own login is used, as before.
func TestOwnLoginWithoutToken(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	l, folder := launcher(t)
	l.Token = func() (string, error) { return "", nil }
	if l.SignedIn() {
		t.Fatal("signed in with neither")
	}
	signIn(t, l)
	if !l.SignedIn() {
		t.Fatal("not signed in with its own login")
	}
	if got := turnToken(t, l, folder); got != "" {
		t.Fatalf("token = %q", got)
	}
}

// A bot with claude.ai connectors uses its own login when it has
// one, though the Mac has the token.
func TestConnectorBotPrefersOwnLogin(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	l, folder := launcher(t)
	l.PreferOwnLogin = true
	l.Token = func() (string, error) { return "sk-ant-oat01-mac", nil }
	signIn(t, l)
	if got := turnToken(t, l, folder); got != "" {
		t.Fatalf("token = %q, want the bot's own login", got)
	}
	// Without connectors, the token wins over a login.
	l.PreferOwnLogin = false
	if got := turnToken(t, l, folder); got != "sk-ant-oat01-mac" {
		t.Fatalf("token = %q", got)
	}
}

// A bot with claude.ai connectors and no login of its own uses the
// token.
func TestConnectorBotUsesTokenWithoutLogin(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	l, folder := launcher(t)
	l.PreferOwnLogin = true
	l.Token = func() (string, error) { return "sk-ant-oat01-mac", nil }
	if got := turnToken(t, l, folder); got != "sk-ant-oat01-mac" {
		t.Fatalf("token = %q", got)
	}
}
