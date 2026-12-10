package claudecode_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	claude "github.com/diagramtale/botropolis-agent-harness-sdk/claudecode"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// standIn is a stand-in `claude`, saying what Claude Code says: its
// version, a sign-in that takes goodCode, its status, and its MCP
// servers.
const standIn = `#!/bin/sh
case "$1 $2" in
"--version ") echo "2.1.330 (Claude Code)" ;;
"auth login")
	echo "Opening browser to sign in…"
	echo "If the browser didn't open, visit: https://claude.com/cai/oauth/authorize?code=true&state=abc"
	printf "Paste code here if prompted > "
	read code
	if [ "$code" = "good#state" ]; then
		echo '{"oauthAccount":{"emailAddress":"owner@example.com"}}' > "$CLAUDE_CONFIG_DIR/.claude.json"
		echo "Login successful."
		exit 0
	fi
	echo "OAuth error: invalid_grant for $code"
	exit 1 ;;
"auth status")
	if [ -f "$CLAUDE_CONFIG_DIR/.claude.json" ]; then echo '{"loggedIn":true,"email":"owner@example.com"}'
	else echo '{"loggedIn":false}'; exit 1; fi ;;
"mcp list")
	echo "Checking MCP server health..."
	echo
	echo "claude.ai Gmail: https://gmail.mcp.claude.com/mcp - ✓ Connected"
	echo "claude.ai Google Calendar: https://gcal.mcp.claude.com/mcp - ✓ Connected"
	echo "claude.ai Slack: https://slack.mcp.claude.com/mcp - ! Needs authentication"
	echo "local: /bin/local mcp - ✓ Connected" ;;
esac
`

const goodCode = "good#state"

// writeStandIn writes the stand-in at path.
func writeStandIn(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(standIn), 0o755); err != nil {
		t.Fatal(err)
	}
}

// noClaude is a machine without Claude Code: a home of its own, and a
// PATH without it.
func noClaude(t *testing.T) string {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	return home
}

// Claude Code has Setup, and says so.
func TestClaudeCodeHasSetup(t *testing.T) {
	h := newHarness(t, harness.Options{}, claude.Config{})
	if _, ok := harness.SetupOf(h); !ok {
		t.Fatal("SetupOf(claudecode) is false")
	}
}

// Installed finds claude on the PATH, or where the installer puts it,
// and names its version; Install runs the installer, with no terminal,
// after which it is found; a failing installer says why, and can be run
// again. (W2)
func TestInstall(t *testing.T) {
	home := noClaude(t)
	var fail atomic.Bool
	fail.Store(true)
	var fetched atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetched.Add(1)
		if fail.Load() {
			w.Write([]byte("echo 'no network here' >&2\nexit 3\n"))
			return
		}
		// What Anthropic's installer does: claude in ~/.local/bin.
		script := "mkdir -p \"$HOME/.local/bin\"\ncat > \"$HOME/.local/bin/claude\" <<'STANDIN'\n" + standIn + "STANDIN\nchmod +x \"$HOME/.local/bin/claude\"\necho installed\n"
		w.Write([]byte(script))
	}))
	defer server.Close()
	h := newHarness(t, harness.Options{}, claude.Config{InstallScript: server.URL + "/install.sh"})
	ctx := context.Background()
	if got := h.Installed(ctx); got.Installed {
		t.Fatalf("Installed on a machine without claude: %+v", got)
	}
	if _, err := h.Install(ctx); err == nil || !strings.Contains(err.Error(), "no network here") {
		t.Fatalf("a failing installer: %v", err)
	}
	if got := h.Installed(ctx); got.Installed {
		t.Fatal("Installed after a failed install")
	}
	fail.Store(false)
	got, err := h.Install(ctx)
	if err != nil || !got.Installed || got.Program != "Claude Code 2.1.330" {
		t.Fatalf("Install = %+v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "claude")); err != nil {
		t.Fatal(err)
	}
	// Installed, it does nothing.
	before := fetched.Load()
	if got, err := h.Install(ctx); err != nil || !got.Installed || fetched.Load() != before {
		t.Fatalf("a second Install = %+v, %v, fetched %d times", got, err, fetched.Load()-before)
	}
}

// Installed finds claude on the PATH too.
func TestInstalledOnThePath(t *testing.T) {
	noClaude(t)
	bin := t.TempDir()
	writeStandIn(t, filepath.Join(bin, "claude"))
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	h := newHarness(t, harness.Options{}, claude.Config{})
	if got := h.Installed(context.Background()); !got.Installed || got.Program != "Claude Code 2.1.330" {
		t.Fatalf("Installed = %+v", got)
	}
}

// The sign-in holds `claude auth login` between its two calls, returns
// its whole address, hands it the code and confirms with auth status; a
// refused code says so without repeating it, and a sign-in can start
// again. (W3)
func TestSignIn(t *testing.T) {
	home := noClaude(t)
	writeStandIn(t, filepath.Join(home, ".local", "bin", "claude"))
	h := newHarness(t, harness.Options{}, claude.Config{})
	ctx := context.Background()
	if _, err := h.FinishSignIn(ctx, goodCode); err == nil {
		t.Fatal("a code was taken with no sign-in started")
	}
	start, err := h.StartSignIn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if start.URL != "https://claude.com/cai/oauth/authorize?code=true&state=abc" || !start.NeedsCode {
		t.Fatalf("StartSignIn = %+v", start)
	}
	const wrong = "wrong#secret"
	_, err = h.FinishSignIn(ctx, wrong)
	if err == nil {
		t.Fatal("a wrong code was taken")
	}
	if strings.Contains(err.Error(), "wrong") || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("the refusal: %v", err)
	}
	if h.Auth().SignedIn {
		t.Fatal("signed in by a refused code")
	}
	if _, err := h.StartSignIn(ctx); err != nil {
		t.Fatal(err)
	}
	// A second start ends the first: the code goes to the second.
	if _, err := h.StartSignIn(ctx); err != nil {
		t.Fatal(err)
	}
	auth, err := h.FinishSignIn(ctx, goodCode)
	if err != nil || !auth.SignedIn || auth.Who != "owner@example.com (claude.ai login)" {
		t.Fatalf("FinishSignIn = %+v, %v", auth, err)
	}
	if got := h.Auth(); !got.SignedIn || got.Who != "owner@example.com (claude.ai login)" {
		t.Fatalf("Auth after signing in = %+v", got)
	}
}

// A sign-in whose process ends right after its address, never asking for
// the code, takes no code: its start fails, or its code is reported as
// never having reached it, never as refused.
func TestSignInEndingAtOnce(t *testing.T) {
	home := noClaude(t)
	bin := filepath.Join(home, ".local", "bin", "claude")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	quitter := "#!/bin/sh\n[ \"$1\" = --version ] && { echo '2.1.330 (Claude Code)'; exit 0; }\necho 'visit: https://claude.com/cai/oauth/authorize?x=1'\necho 'no browser here' >&2\nexit 1\n"
	if err := os.WriteFile(bin, []byte(quitter), 0o755); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, harness.Options{}, claude.Config{})
	ctx := context.Background()
	for range 20 {
		if _, err := h.StartSignIn(ctx); err == nil {
			// It was held before it ended.
			if _, err := h.FinishSignIn(ctx, goodCode); err == nil || strings.Contains(err.Error(), "was refused") {
				t.Fatalf("a code for a sign-in that ended: %v", err)
			}
		}
	}
}

// The programs Claude Code's installer puts in place are protected from
// shell commands before they are installed, as the host reads Protected
// once, before the bot installs it.
func TestProtectedBeforeInstall(t *testing.T) {
	home := noClaude(t)
	h := newHarness(t, harness.Options{}, claude.Config{})
	noExec := h.Protected().NoExec
	for _, want := range []string{
		filepath.Join(home, ".local", "bin", "claude"),
		filepath.Join(home, ".local", "share", "claude"),
		"/usr/local/bin/claude",
	} {
		if !slices.Contains(noExec, want) {
			t.Errorf("NoExec misses %s: %q", want, noExec)
		}
	}
}

// Two Installs at once run the installer once.
func TestInstallTwiceAtOnce(t *testing.T) {
	noClaude(t)
	var fetched atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetched.Add(1)
		script := "sleep 0.3\nmkdir -p \"$HOME/.local/bin\"\ncat > \"$HOME/.local/bin/claude\" <<'STANDIN'\n" + standIn + "STANDIN\nchmod +x \"$HOME/.local/bin/claude\"\n"
		w.Write([]byte(script))
	}))
	defer server.Close()
	h := newHarness(t, harness.Options{}, claude.Config{InstallScript: server.URL + "/install.sh"})
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var got harness.Install
			got, errs[i] = h.Install(context.Background())
			if errs[i] == nil && !got.Installed {
				errs[i] = errors.New("not installed")
			}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if fetched.Load() != 1 {
		t.Fatalf("the installer ran %d times", fetched.Load())
	}
}

// Without Claude Code, a sign-in says it isn't installed.
func TestSignInWithoutClaude(t *testing.T) {
	noClaude(t)
	h := newHarness(t, harness.Options{}, claude.Config{})
	if _, err := h.StartSignIn(context.Background()); err == nil || !strings.Contains(err.Error(), "isn't installed") {
		t.Fatalf("StartSignIn = %v", err)
	}
}

// Connectors are the claude.ai connectors listed connected.
func TestConnectors(t *testing.T) {
	home := noClaude(t)
	writeStandIn(t, filepath.Join(home, ".local", "bin", "claude"))
	h := newHarness(t, harness.Options{}, claude.Config{})
	got, err := h.Connectors(context.Background())
	if err != nil || strings.Join(got, ",") != "Gmail,Google Calendar" {
		t.Fatalf("Connectors = %q, %v", got, err)
	}
}
