package opencode_test

import (
	"archive/tar"
	"archive/zip"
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
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
	"github.com/diagramtale/botropolis-agent-harness-sdk/internal/opencodestandin"
	"github.com/diagramtale/botropolis-agent-harness-sdk/opencode"
)

// alone keeps the machine's own OpenCode out of sight: no PATH, and a
// home of the test's.
func alone(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
}

func options(t *testing.T) harness.Options {
	return harness.Options{Home: t.TempDir(), WorkDir: t.TempDir(), HostTools: harness.MCPServer{Name: "host", Command: []string{"/bin/host", "mcp"}}}
}

// release serves a release of one asset, a stand-in opencode for this
// machine, published with digest (its own when empty).
func release(t *testing.T, digest string) string {
	t.Helper()
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
	if arch == "" || (runtime.GOOS != "linux" && runtime.GOOS != "darwin") {
		t.Skip("OpenCode has no release for this machine")
	}
	script := []byte("#!/bin/sh\necho opencode v1.2.3\n")
	var archive bytes.Buffer
	name := "opencode-" + runtime.GOOS + "-" + arch
	if runtime.GOOS == "darwin" {
		name += ".zip"
		zw := zip.NewWriter(&archive)
		header := &zip.FileHeader{Name: "opencode", Method: zip.Deflate}
		header.SetMode(0o755)
		w, _ := zw.CreateHeader(header)
		_, _ = w.Write(script)
		_ = zw.Close()
	} else {
		name += ".tar.gz"
		gz := gzip.NewWriter(&archive)
		tw := tar.NewWriter(gz)
		_ = tw.WriteHeader(&tar.Header{Name: "opencode", Mode: 0o755, Size: int64(len(script)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(script)
		_ = tw.Close()
		_ = gz.Close()
	}
	if digest == "" {
		sum := sha256.Sum256(archive.Bytes())
		digest = "sha256:" + hex.EncodeToString(sum[:])
	}
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/release":
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v1.2.3", "assets": []any{
				map[string]any{"name": "opencode-desktop-linux-amd64.deb", "browser_download_url": server.URL + "/other", "digest": digest},
				map[string]any{"name": name, "browser_download_url": server.URL + "/asset", "digest": digest},
			}})
		case "/asset":
			_, _ = w.Write(archive.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL + "/release"
}

func TestInstall(t *testing.T) {
	alone(t)
	dir := t.TempDir()
	h, err := opencode.New(options(t), opencode.Config{Self: []string{"/bin/opencode-harness"}, Releases: release(t, ""), InstallDir: dir})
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
	if !installed.Installed || installed.Program != "OpenCode 1.2.3" {
		t.Fatalf("installed = %+v", installed)
	}
	if !slices.Contains(h.Protected().NoExec, filepath.Join(dir, "opencode")) {
		t.Fatalf("the installed opencode is not kept from shell commands: %v", h.Protected().NoExec)
	}
	if !strings.HasSuffix(opencode.Release, "/releases/tags/v"+opencode.Version) {
		t.Fatalf("Install does not install the release the lockdown was checked against: %s", opencode.Release)
	}
}

func TestInstallRefusesAChecksumThatDoesNotMatch(t *testing.T) {
	alone(t)
	dir := t.TempDir()
	h, err := opencode.New(options(t), opencode.Config{Self: []string{"/bin/opencode-harness"}, Releases: release(t, "sha256:"+strings.Repeat("0", 64)), InstallDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if _, err := h.Install(context.Background()); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "opencode")); err == nil {
		t.Fatal("installed an opencode whose checksum did not match")
	}
}

// signInHarness is the harness over the stand-in opencode, signed out,
// its sign-in approved once the file approve names exists.
func signInHarness(t *testing.T, approve string) *opencode.Harness {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(testEnv, "1")
	t.Setenv("STANDIN_APPROVE", approve)
	h, err := opencode.New(options(t), opencode.Config{Program: exe, Self: []string{exe}, Data: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func TestSignIn(t *testing.T) {
	approve := filepath.Join(t.TempDir(), "approve")
	h := signInHarness(t, approve)
	if h.Auth().SignedIn {
		t.Fatal("signed in before signing in")
	}
	start, err := h.StartSignIn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if start.URL != "https://auth.example.test/openai/device" || start.Code != "ABCD-12345" || start.NeedsCode {
		t.Fatalf("start = %+v", start)
	}
	if err := os.WriteFile(approve, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	auth, err := h.FinishSignIn(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if !auth.SignedIn || !h.Auth().SignedIn || auth.Who != "OpenCode sign-in (Stand-in openai)" {
		t.Fatalf("auth = %+v", auth)
	}
}

// TestSignInChoices: OpenCode signs in to ChatGPT, GitHub Copilot or
// OpenCode Zen, each with a device code, and to no other.
func TestSignInChoices(t *testing.T) {
	approve := filepath.Join(t.TempDir(), "approve")
	h := signInHarness(t, approve)
	var labels []string
	for _, choice := range h.SignInChoices(context.Background()) {
		labels = append(labels, choice.ID+"="+choice.Label)
	}
	if strings.Join(labels, ",") != "chatgpt=ChatGPT,github-copilot=GitHub Copilot,opencode-zen=OpenCode Zen" {
		t.Fatalf("choices = %v", labels)
	}
	if _, err := h.StartSignInWith(context.Background(), "anthropic"); err == nil {
		t.Fatal("a sign-in not offered was started")
	}
	for choice, integration := range map[string]string{"github-copilot": "github-copilot", "opencode-zen": "opencode"} {
		start, err := h.StartSignInWith(context.Background(), choice)
		if err != nil {
			t.Fatal(err)
		}
		if start.URL != "https://auth.example.test/"+integration+"/device" || start.Code == "" {
			t.Fatalf("%s: start = %+v", choice, start)
		}
	}
	if err := os.WriteFile(approve, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	auth, err := h.FinishSignIn(context.Background(), "")
	if err != nil || auth.Who != "OpenCode sign-in (Stand-in opencode)" {
		t.Fatalf("the last sign-in started is not the one finished: %+v, %v", auth, err)
	}
}

// TestGateRefusesBuiltins: a turn's configuration turns every tool of
// OpenCode's own off but the proxied servers', and the person's and the
// work folder's configuration are left out; OpenCode's own tools are
// refused by Probe; a turn in which OpenCode ran one anyway is stopped and
// fails; and a gate that allows the host's tools alone refuses the
// harness's shell.
func TestGateRefusesBuiltins(t *testing.T) {
	h := standIn(t, options(t), nil)
	data, withAgent := h.TurnConfig(harness.Turn{Prompt: "hi", SystemPrompt: "be brief", Disallowed: []string{"mcp-host_delete"}})
	var config struct {
		Tools       map[string]bool `json:"tools"`
		Automations *bool           `json:"automations"`
		WebSearch   *bool           `json:"websearch"`
		MCP         struct {
			Servers map[string]struct {
				Command  []string `json:"command"`
				CodeMode bool     `json:"codemode"`
			} `json:"servers"`
		} `json:"mcp"`
		Agents map[string]struct {
			System string `json:"system"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	if on, ok := config.Tools["*"]; !ok || on {
		t.Fatalf("OpenCode's own tools are not all off: %v", config.Tools)
	}
	if len(config.Tools) != 4 || !config.Tools["mcp-host_*"] || !config.Tools["mcp-"+opencode.ShellServer+"_*"] || config.Tools["mcp-host_delete"] {
		t.Fatalf("tools = %v", config.Tools)
	}
	if config.Automations == nil || *config.Automations || config.WebSearch == nil || *config.WebSearch {
		t.Fatalf("automations or web search are on: %s", data)
	}
	for name, server := range config.MCP.Servers {
		if len(server.Command) < 2 || server.Command[1] != "mcp-proxy" && server.Command[1] != "mcp-shell" || server.CodeMode {
			t.Errorf("the server %s is not behind the gate, or is in code mode: %+v", name, server)
		}
	}
	if !withAgent || config.Agents["host"].System != "be brief" {
		t.Fatalf("the turn's instructions are not its agent's: %s", data)
	}
	args := strings.Join(h.Args(harness.Turn{}, "ses_1", withAgent), " ")
	if !strings.Contains(args, "--agent host") || !strings.Contains(args, "--session ses_1") || !strings.Contains(args, "--standalone") {
		t.Fatalf("args = %s", args)
	}

	// Servers named as OpenCode's own tools begin turn none of them back
	// on: a server's tools are turned on as mcp-<server>_*, which none of
	// OpenCode's own matches.
	own := []string{"shell", "read", "write", "edit", "webfetch", "websearch", "execute", "subagent", "apply_patch", "plan_enter", "plan_exit", "automation_create", "opencode_worktree_create", "opencode_session_move", "generate_image", "theirs_delete", "host_send"}
	named := options(t)
	named.HostTools.Name = "opencode"
	for _, name := range []string{"apply", "plan", "automation", "generate"} {
		named.Servers = append(named.Servers, harness.MCPServer{Name: name, Command: []string{"/bin/" + name}})
	}
	risky := standIn(t, named, nil)
	data, _ = risky.TurnConfig(harness.Turn{Prompt: "hi"})
	var riskyConfig struct {
		Tools map[string]bool `json:"tools"`
	}
	if err := json.Unmarshal(data, &riskyConfig); err != nil {
		t.Fatal(err)
	}
	for _, tool := range own {
		for pattern, on := range riskyConfig.Tools {
			prefix, wildcard := strings.CutSuffix(pattern, "*")
			if on && (pattern == tool || wildcard && strings.HasPrefix(tool, prefix)) {
				t.Errorf("OpenCode's own %s is turned on by %q", tool, pattern)
			}
		}
		if decision, err := risky.Probe(context.Background(), harness.ToolCall{Name: tool}); err != nil || decision.Allowed || !strings.Contains(decision.Reason, "refused") {
			t.Errorf("with servers named as OpenCode's tools, a probe of its own %s = %+v, %v", tool, decision, err)
		}
	}

	for _, tool := range own {
		decision, err := h.Probe(context.Background(), harness.ToolCall{Name: tool})
		if err != nil || decision.Allowed || !strings.Contains(decision.Reason, "refused") {
			t.Errorf("a probe of OpenCode's own %s = %+v, %v", tool, decision, err)
		}
	}

	started := time.Now()
	result, err := h.Run(context.Background(), harness.Turn{Prompt: opencodestandin.OwnPrefix + "shell"})
	if err == nil || !strings.Contains(err.Error(), "a tool of its own (shell)") {
		t.Fatalf("a turn in which OpenCode ran its own shell = %+v, %v", result, err)
	}
	if time.Since(started) > 20*time.Second {
		t.Fatal("the turn was not stopped when OpenCode ran its own tool")
	}

	hostOnly := gateFunc(func(call harness.ToolCall) harness.Decision {
		if call.Kind == harness.Host {
			return harness.Decision{Allowed: true}
		}
		return harness.Decision{Reason: "only the host's tools here"}
	})
	marker := filepath.Join(t.TempDir(), "ran")
	h = standIn(t, options(t), hostOnly)
	result, err = h.Run(context.Background(), harness.Turn{Prompt: "run: touch " + marker})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a shell call ran past a gate allowing the host's tools alone")
	}
	if len(result.Calls) != 1 || !result.Calls[0].IsError || !strings.Contains(result.Calls[0].Output, "only the host's tools here") {
		t.Fatalf("calls = %+v", result.Calls)
	}
}

type gateFunc func(harness.ToolCall) harness.Decision

func (f gateFunc) Decide(_ context.Context, call harness.ToolCall) harness.Decision { return f(call) }

// TestNoSecretInLogsOrPrompt: the sign-in stays in OpenCode's own folder,
// which no tool call may read, and is in no turn's configuration nor
// command line; the providers' keys are removed from shell commands; a
// failed sign-in's error does not hold its code.
func TestNoSecretInLogsOrPrompt(t *testing.T) {
	const secret = "secret-token-value"
	approve := filepath.Join(t.TempDir(), "approve")
	h := signInHarness(t, approve)
	t.Setenv("OPENAI_API_KEY", secret)
	if _, err := h.StartSignIn(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(approve, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	auth, err := h.FinishSignIn(context.Background(), "")
	if err != nil || strings.Contains(auth.Who, secret) {
		t.Fatalf("auth = %+v, %v", auth, err)
	}
	turn := harness.Turn{Prompt: "hi", Env: []string{"HOST_CONVERSATION=c"}}
	data, withAgent := h.TurnConfig(turn)
	if strings.Contains(string(data), secret) || strings.Contains(strings.Join(h.Args(turn, "", withAgent), " "), secret) {
		t.Fatal("a turn's configuration or command line holds a secret")
	}
	protected := h.Protected()
	for _, name := range []string{"OPENAI_API_KEY", "GITHUB_TOKEN", "OPENCODE_CONFIG_CONTENT", "XDG_DATA_HOME"} {
		if !slices.Contains(protected.Unset, name) {
			t.Errorf("%s is not removed from shell commands", name)
		}
	}
	if len(protected.NoRead) == 0 || len(protected.NoWrite) == 0 {
		t.Fatalf("OpenCode's folder is not kept from tool calls: %+v", protected)
	}
	for _, dir := range protected.NoRead {
		if _, err := os.Stat(filepath.Join(dir, "opencode", "standin-auth.json")); err == nil {
			goto kept
		}
	}
	t.Fatalf("the sign-in is in no folder kept from reading: %v", protected.NoRead)
kept:

	// A sign-in that ends without finishing says why, without its code.
	t.Setenv("STANDIN_LOGIN_FAIL", "1")
	expire := filepath.Join(t.TempDir(), "expire")
	failing := signInHarness(t, expire)
	start, err := failing.StartSignIn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := failing.FinishSignIn(ctx, ""); err == nil {
		t.Fatal("a cancelled wait for the sign-in returned no error")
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
}
