package claudecode_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	claude "github.com/diagramtale/botropolis-agent-harness-sdk/claudecode"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// shim is a `claude` that is not Claude Code: it refuses to run, as a
// machine's own wrapper may.
const shim = "#!/bin/sh\necho 'claude: name a profile' >&2\nexit 127\n"

func writeFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

// A `claude` that isn't Claude Code is passed over: on the PATH and
// where the installer links it, the newest of the installer's versions is
// found instead. (W12.1)
func TestFindsTheRealClaudeCode(t *testing.T) {
	home := noClaude(t)
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "claude"), shim)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	writeFile(t, filepath.Join(home, ".local", "bin", "claude"), shim)
	versions := filepath.Join(home, ".local", "share", "claude", "versions")
	writeStandIn(t, filepath.Join(versions, "2.1.330"))
	writeFile(t, filepath.Join(versions, "2.1.40"), "#!/bin/sh\necho '2.1.40 (Claude Code)'\n")
	writeFile(t, filepath.Join(versions, "notes"), "#!/bin/sh\necho '9.9.9 (Claude Code)'\n")
	h := newHarness(t, harness.Options{}, claude.Config{})
	if got := h.Installed(context.Background()); !got.Installed || got.Program != "Claude Code 2.1.330" {
		t.Fatalf("Installed = %+v", got)
	}
	// The sign-in runs it too, not the shim.
	if _, err := h.StartSignIn(context.Background()); err != nil {
		t.Fatalf("StartSignIn: %v", err)
	}
}

// Where only a `claude` that isn't Claude Code is found, in the
// installer's place, Install says so, naming it, and never runs the
// installer over it. (W12.2)
func TestNoInstallOverAShim(t *testing.T) {
	home := noClaude(t)
	linked := filepath.Join(home, ".local", "bin", "claude")
	writeFile(t, linked, shim)
	var fetched atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetched.Add(1)
		w.Write([]byte("echo installed\n"))
	}))
	defer server.Close()
	h := newHarness(t, harness.Options{}, claude.Config{InstallScript: server.URL + "/install.sh"})
	if got := h.Installed(context.Background()); got.Installed {
		t.Fatalf("a shim taken for Claude Code: %+v", got)
	}
	_, err := h.Install(context.Background())
	if err == nil || !strings.Contains(err.Error(), linked) || !strings.Contains(err.Error(), "isn't Claude Code") {
		t.Fatalf("Install over a shim: %v", err)
	}
	if fetched.Load() != 0 {
		t.Fatal("the installer was run over the shim")
	}
	if data, _ := os.ReadFile(linked); string(data) != shim {
		t.Fatal("the shim was changed")
	}
}

// machineClaude is a stand-in `claude` whose machine configuration, with
// no CLAUDE_CONFIG_DIR, is signed in when $HOME/.claude.json is there,
// and whose turns say the CLAUDE_CONFIG_DIR and arguments they ran with.
const machineClaude = `#!/bin/sh
case "$1 $2" in
"--version ") echo "2.1.330 (Claude Code)"; exit 0 ;;
"auth status")
	if [ -z "$CLAUDE_CONFIG_DIR" ] && [ -f "$HOME/.claude.json" ]; then echo '{"loggedIn":true,"email":"machine@example.com"}'
	elif [ -n "$CLAUDE_CONFIG_DIR" ] && [ -f "$CLAUDE_CONFIG_DIR/.claude.json" ]; then echo '{"loggedIn":true,"email":"own@example.com"}'
	else echo '{"loggedIn":false}'; exit 1; fi
	exit 0 ;;
esac
printf '%s\n' "$*" > "$(dirname "$0")/args"
read -r frame
printf '{"type":"result","result":"config=%s","is_error":false,"session_id":"s1"}\n' "$CLAUDE_CONFIG_DIR"
cat > /dev/null
`

// The default profile reuses the machine's own sign-in and folder when
// it is signed in there: turns run with no CLAUDE_CONFIG_DIR, read none
// of the machine's settings, nor remove them; a conversation is continued
// only in the configuration it began in; signed out, the bot's own
// folder is used again; the machine's configuration is protected.
// (W12.3, W12.4, W12.5)
func TestTheMachinesSignIn(t *testing.T) {
	defer claude.SetMachineRecheck(0)()
	home := noClaude(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "/elsewhere")
	folder := t.TempDir()
	program := filepath.Join(folder, "claude")
	writeFile(t, program, machineClaude)
	work := filepath.Join(folder, "work")
	own := filepath.Join(folder, "claude-config")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, harness.Options{WorkDir: work}, claude.Config{Program: program, ConfigDir: own, MachineLogin: true})
	ctx := context.Background()

	// Signed out everywhere: no sign-in, setup's step to take.
	if got := h.Auth(); got.SignedIn {
		t.Fatalf("signed in with no login: %+v", got)
	}
	// The machine signed in.
	machineSettings := filepath.Join(home, ".claude", "settings.json")
	writeFile(t, machineSettings, `{"model":"opus"}`)
	writeFile(t, filepath.Join(home, ".claude.json"), `{}`)
	if got := h.Auth(); !got.SignedIn || got.Who != "machine@example.com (this machine's claude.ai login)" {
		t.Fatalf("Auth with the machine signed in = %+v", got)
	}
	result, err := h.Run(ctx, harness.Turn{Prompt: "hi"})
	if err != nil || result.Text != "config=" {
		t.Fatalf("a turn on the machine's login: %+v, %v", result, err)
	}
	args, _ := os.ReadFile(filepath.Join(folder, "args"))
	if !strings.Contains(string(args), "--setting-sources project,local") || strings.Contains(string(args), "--continue") {
		t.Fatalf("args: %s", args)
	}
	if _, err := os.Stat(machineSettings); err != nil {
		t.Fatalf("the machine's settings were removed: %v", err)
	}
	if _, err := h.Run(ctx, harness.Turn{Prompt: "again"}); err != nil {
		t.Fatal(err)
	}
	if args, _ := os.ReadFile(filepath.Join(folder, "args")); !strings.Contains(string(args), "--continue") {
		t.Fatalf("the conversation wasn't continued: %s", args)
	}

	// The machine signed out, the bot's own folder signed in: its turns
	// run there, and the machine's conversation isn't continued in it.
	os.Remove(filepath.Join(home, ".claude.json"))
	writeFile(t, filepath.Join(own, ".claude.json"), `{"oauthAccount":{"emailAddress":"own@example.com"}}`)
	if got := h.Auth(); got.Who != "own@example.com (claude.ai login)" {
		t.Fatalf("Auth on the bot's own login = %+v", got)
	}
	result, err = h.Run(ctx, harness.Turn{Prompt: "hi"})
	if err != nil || result.Text != "config="+own {
		t.Fatalf("a turn on the bot's own login: %+v, %v", result, err)
	}
	args, _ = os.ReadFile(filepath.Join(folder, "args"))
	if strings.Contains(string(args), "--continue") || strings.Contains(string(args), "--setting-sources") {
		t.Fatalf("args: %s", args)
	}

	protected := h.Protected()
	for _, want := range []string{filepath.Join(home, ".claude"), filepath.Join(home, ".claude.json"), own} {
		if !slices.Contains(protected.NoWrite, want) {
			t.Errorf("NoWrite misses %s: %q", want, protected.NoWrite)
		}
	}
	if !slices.Contains(protected.MayWrite, filepath.Join(home, ".claude", "projects")) {
		t.Errorf("MayWrite: %q", protected.MayWrite)
	}
}

// The profile's own login comes before the machine's: signed in at
// both, turns use the profile's folder, so signing the host in again from
// setup takes over from a machine login it can't change (such as one
// whose plan has ended); the profile's login gone, the machine's is used
// again; a long-lived token still comes first.
func TestTheOwnLoginBeforeTheMachines(t *testing.T) {
	defer claude.SetMachineRecheck(0)()
	home := noClaude(t)
	folder := t.TempDir()
	program := filepath.Join(folder, "claude")
	writeFile(t, program, machineClaude)
	work := filepath.Join(folder, "work")
	own := filepath.Join(folder, "claude-config")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, ".claude.json"), `{}`)
	writeFile(t, filepath.Join(own, ".claude.json"), `{"oauthAccount":{"emailAddress":"own@example.com"}}`)
	token := ""
	h := newHarness(t, harness.Options{WorkDir: work}, claude.Config{Program: program, ConfigDir: own, MachineLogin: true,
		Token: func() (string, error) { return token, nil }})
	ctx := context.Background()
	if got := h.Auth(); got.Who != "own@example.com (claude.ai login)" {
		t.Fatalf("Auth signed in at both = %+v", got)
	}
	result, err := h.Run(ctx, harness.Turn{Prompt: "hi"})
	if err != nil || result.Text != "config="+own {
		t.Fatalf("a turn signed in at both: %+v, %v", result, err)
	}

	os.Remove(filepath.Join(own, ".claude.json"))
	if got := h.Auth(); got.Who != "machine@example.com (this machine's claude.ai login)" {
		t.Fatalf("Auth with the own login gone = %+v", got)
	}

	writeFile(t, filepath.Join(own, ".claude.json"), `{"oauthAccount":{"emailAddress":"own@example.com"}}`)
	token = "a-token"
	if got := h.Auth(); got.Who != "a long-lived Claude token" {
		t.Fatalf("Auth with a token = %+v", got)
	}
}

// Without MachineLogin, as for a named profile, the machine's sign-in is
// never used. (W12.3)
func TestNoMachineSignInUnlessAsked(t *testing.T) {
	defer claude.SetMachineRecheck(0)()
	home := noClaude(t)
	folder := t.TempDir()
	program := filepath.Join(folder, "claude")
	writeFile(t, program, machineClaude)
	writeFile(t, filepath.Join(home, ".claude.json"), `{}`)
	h := newHarness(t, harness.Options{WorkDir: filepath.Join(folder, "work")}, claude.Config{Program: program, ConfigDir: filepath.Join(folder, "own")})
	if got := h.Auth(); got.SignedIn {
		t.Fatalf("the machine's sign-in used unasked: %+v", got)
	}
	if slices.Contains(h.Protected().NoWrite, filepath.Join(home, ".claude.json")) {
		t.Fatal("protected unasked")
	}
}
