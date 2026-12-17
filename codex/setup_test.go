package codex_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/diagramtale/botropolis-agent-harness-sdk/codex"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// alone keeps the machine's own Codex out of sight: no PATH, and a home
// of the test's.
func alone(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
}

func options(t *testing.T) harness.Options {
	return harness.Options{Home: t.TempDir(), WorkDir: t.TempDir(), HostTools: harness.MCPServer{Name: "host", Command: []string{"/bin/host", "mcp"}}}
}

// release serves a release of one asset, a stand-in codex for this
// machine, published with digest (its own when empty).
func release(t *testing.T, digest string) string {
	t.Helper()
	target := map[string]string{"linux/amd64": "x86_64-unknown-linux-musl", "linux/arm64": "aarch64-unknown-linux-musl", "darwin/arm64": "aarch64-apple-darwin", "darwin/amd64": "x86_64-apple-darwin"}[runtime.GOOS+"/"+runtime.GOARCH]
	if target == "" {
		t.Skip("Codex has no release for this machine")
	}
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	script := []byte("#!/bin/sh\necho codex-cli 1.2.3\n")
	_ = tw.WriteHeader(&tar.Header{Name: "codex-" + target, Mode: 0o755, Size: int64(len(script)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(script)
	_ = tw.Close()
	_ = gz.Close()
	if digest == "" {
		sum := sha256.Sum256(archive.Bytes())
		digest = "sha256:" + hex.EncodeToString(sum[:])
	}
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "rust-v1.2.3", "assets": []any{map[string]any{
				"name": "codex-" + target + ".tar.gz", "browser_download_url": server.URL + "/asset", "digest": digest,
			}}})
		case "/asset":
			_, _ = w.Write(archive.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL + "/latest"
}

func TestInstall(t *testing.T) {
	alone(t)
	dir := t.TempDir()
	h, err := codex.New(options(t), codex.Config{Self: []string{"/bin/codex-harness"}, Releases: release(t, ""), InstallDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if h.Installed(context.Background()).Installed {
		t.Fatal("installed before Install")
	}
	installed, err := h.Install(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !installed.Installed || installed.Program != "Codex 1.2.3" {
		t.Fatalf("installed = %+v", installed)
	}
	if _, err := os.Stat(filepath.Join(dir, "codex")); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(h.Protected().NoExec, filepath.Join(dir, "codex")) {
		t.Fatalf("the installed codex is not kept from shell commands: %v", h.Protected().NoExec)
	}
}

func TestInstallRefusesAChecksumThatDoesNotMatch(t *testing.T) {
	alone(t)
	dir := t.TempDir()
	h, err := codex.New(options(t), codex.Config{Self: []string{"/bin/codex-harness"}, Releases: release(t, "sha256:"+strings.Repeat("0", 64)), InstallDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if _, err := h.Install(context.Background()); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "codex")); err == nil {
		t.Fatal("installed a codex whose checksum did not match")
	}
}

func TestSignIn(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(testEnv, "1")
	approve := filepath.Join(t.TempDir(), "approve")
	t.Setenv("STANDIN_APPROVE", approve)
	home := t.TempDir()
	h, err := codex.New(options(t), codex.Config{Program: exe, Self: []string{exe}, CodexHome: home})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if h.Auth().SignedIn {
		t.Fatal("signed in before signing in")
	}
	start, err := h.StartSignIn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if start.URL != "https://auth.example.test/codex/device" || start.Code != "ABCD-12345" || start.NeedsCode {
		t.Fatalf("start = %+v", start)
	}
	if err := os.WriteFile(approve, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	auth, err := h.FinishSignIn(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if !auth.SignedIn || !h.Auth().SignedIn {
		t.Fatalf("auth = %+v", auth)
	}
}

// TestGateRefusesBuiltins: a turn has none of Codex's own tools (its
// shell, web search and the rest are off, its sandbox read-only), the
// hook denies any tool that is not one of the proxied servers', and a
// gate that allows the host's tools alone refuses the harness's shell.
func TestGateRefusesBuiltins(t *testing.T) {
	h := standIn(t, options(t), nil)
	args := strings.Join(h.Args(harness.Turn{Prompt: "hi"}, ""), "\n")
	for _, off := range []string{"features.shell_tool=false", "features.unified_exec=false", "features.browser_use=false", "features.computer_use=false", "features.view_image=false", "features.skill_search=false", "features.workspace_dependencies=false", "features.realtime_conversation=false", "features.worktrees=false", "features.in_app_local_automation=false", `web_search="disabled"`, "read-only", `approval_policy="never"`} {
		if !strings.Contains(args, off) {
			t.Errorf("a turn's command line lacks %s", off)
		}
	}
	for _, tool := range []string{"shell", "exec_command", "apply_patch", "web_search", "view_image", "read_file", "collaborationspawn_agent", "mcp__theirs__delete", "mcp__host"} {
		var out bytes.Buffer
		input, _ := json.Marshal(map[string]string{"tool_name": tool})
		if err := codex.RunHook(bytes.NewReader(input), &out, []string{"host", codex.ShellServer}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), `"deny"`) {
			t.Errorf("the hook let %s through", tool)
		}
	}
	var out bytes.Buffer
	if err := codex.RunHook(strings.NewReader(`{"tool_name":"mcp__host__send"}`), &out, []string{"host", codex.ShellServer}); err != nil || out.Len() != 0 {
		t.Errorf("the hook stood in the way of the host's tool: %q, %v", out.String(), err)
	}

	hostOnly := gateFunc(func(call harness.ToolCall) harness.Decision {
		if call.Kind == harness.Host {
			return harness.Decision{Allowed: true}
		}
		return harness.Decision{Reason: "only the host's tools here"}
	})
	marker := filepath.Join(t.TempDir(), "ran")
	h = standIn(t, options(t), hostOnly)
	result, err := h.Run(context.Background(), harness.Turn{Prompt: "run: touch " + marker})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a shell call ran past a gate allowing the host's tools alone")
	}
	if len(result.Calls) != 1 || !result.Calls[0].IsError || !strings.Contains(result.Calls[0].Output, "only the host's tools here") {
		t.Fatalf("calls = %+v", result.Calls)
	}
	decision, err := h.Probe(context.Background(), harness.ToolCall{Name: "apply_patch", Kind: harness.Edit})
	if err != nil || decision.Allowed {
		t.Fatalf("a probe of Codex's own apply_patch = %+v, %v", decision, err)
	}
}

type gateFunc func(harness.ToolCall) harness.Decision

func (f gateFunc) Decide(_ context.Context, call harness.ToolCall) harness.Decision { return f(call) }

// TestNoSecretInLogsOrPrompt: the sign-in stays in Codex's own file,
// which no tool call may read, and is in no turn's command line nor its
// servers' environment; a failed sign-in's error does not hold its code.
func TestNoSecretInLogsOrPrompt(t *testing.T) {
	const secret = "secret-token-value"
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"tokens":{"access_token":"`+secret+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", secret)
	exe, _ := os.Executable()
	h, err := codex.New(options(t), codex.Config{Program: exe, Self: []string{exe}, CodexHome: home})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if !h.Auth().SignedIn || strings.Contains(h.Auth().Who, secret) {
		t.Fatalf("auth = %+v", h.Auth())
	}
	if args := strings.Join(h.Args(harness.Turn{Prompt: "hi", Env: []string{"HOST_CONVERSATION=c"}}, ""), " "); strings.Contains(args, secret) {
		t.Fatal("a turn's command line holds the sign-in")
	}
	protected := h.Protected()
	if !slices.Contains(protected.NoRead, filepath.Join(home, "auth.json")) || !slices.Contains(protected.NoWrite, home) {
		t.Fatalf("the sign-in is not kept from tool calls: %+v", protected)
	}
	for _, name := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_HOME"} {
		if !slices.Contains(protected.Unset, name) {
			t.Errorf("%s is not removed from shell commands", name)
		}
	}

	// A sign-in that ends without finishing says why, without its code.
	t.Setenv(testEnv, "1")
	approve := filepath.Join(t.TempDir(), "approve")
	t.Setenv("STANDIN_APPROVE", approve)
	other, err := codex.New(options(t), codex.Config{Program: exe, Self: []string{exe}, CodexHome: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	start, err := other.StartSignIn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := other.FinishSignIn(ctx, ""); err == nil {
		t.Fatal("a cancelled wait for the sign-in returned no error")
	}
	t.Setenv("STANDIN_LOGIN_FAIL", "1")
	expire := filepath.Join(t.TempDir(), "expire")
	t.Setenv("STANDIN_APPROVE", expire)
	failing, err := codex.New(options(t), codex.Config{Program: exe, Self: []string{exe}, CodexHome: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer failing.Close()
	start, err = failing.StartSignIn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if start.Code != "ABCD-12345" {
		t.Fatalf("start = %+v", start)
	}
	if err := os.WriteFile(expire, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = failing.FinishSignIn(context.Background(), "")
	if err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("a failed sign-in's error does not say why: %v", err)
	}
	if strings.Contains(err.Error(), start.Code) || strings.Contains(err.Error(), secret) {
		t.Fatalf("a failed sign-in's error holds a secret: %v", err)
	}
	t.Setenv("STANDIN_LOGIN_FAIL", "")
	t.Setenv("STANDIN_APPROVE", approve)
	if _, err := other.StartSignIn(context.Background()); err != nil {
		t.Fatal(err)
	}
	other.Close()
}
