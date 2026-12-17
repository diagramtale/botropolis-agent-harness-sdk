package codex

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// Releases is Codex's latest release on GitHub's API: its assets, each with
// its sha256 digest.
const Releases = "https://api.github.com/repos/openai/codex/releases/latest"

// The bounds of an install and a sign-in.
const (
	installWait    = 15 * time.Minute
	versionWait    = 15 * time.Second
	signInStart    = time.Minute
	signInLifetime = 15 * time.Minute
)

// maxDownload bounds the archive Install downloads.
const maxDownload = 512 << 20

// installer installs Codex, one install at a time.
type installer struct {
	releases string
	dir      string
	running  sync.Mutex
}

// folder is where Install puts `codex`.
func (i *installer) folder() string {
	if i.dir != "" {
		return i.dir
	}
	user, _ := os.UserHomeDir()
	return filepath.Join(user, ".codex-harness", "bin")
}

// codexBins are where `codex` is found besides the PATH: where Install
// puts it, and where Codex's own installers do.
func codexBins(installDir string) []string {
	user, _ := os.UserHomeDir()
	return []string{filepath.Join(installDir, "codex"), filepath.Join(user, ".local", "bin", "codex"), "/opt/homebrew/bin/codex", "/usr/local/bin/codex"}
}

// findProgram is the `codex` program: a path as it is, else name on the
// PATH, else where Install and Codex's installers put it.
func findProgram(name, installDir string) (string, bool) {
	if name == "" {
		name = "codex"
	}
	if strings.ContainsRune(name, filepath.Separator) {
		return name, executable(name)
	}
	if path, err := exec.LookPath(name); err == nil {
		return path, true
	}
	if name == "codex" {
		for _, candidate := range codexBins(installDir) {
			if executable(candidate) {
				return candidate, true
			}
		}
	}
	return name, false
}

func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}

// version is `codex --version`'s, such as "0.178.0"; empty when it says
// none.
func version(ctx context.Context, program string) string {
	ctx, cancel := context.WithTimeout(ctx, versionWait)
	defer cancel()
	out, err := exec.CommandContext(ctx, program, "--version").Output()
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 || fields[0] != "codex-cli" {
		return ""
	}
	return fields[1]
}

// Installed says whether `codex` is found, and its version.
func (h *Harness) Installed(ctx context.Context) harness.Install {
	program, found := findProgram(h.program, h.installer.folder())
	if !found {
		return harness.Install{}
	}
	name := "Codex"
	if v := version(ctx, program); v != "" {
		name += " " + v
	}
	return harness.Install{Installed: true, Program: name}
}

// target is Codex's name for this machine, as its release assets are
// named; "" for one it has no release for.
func target() string {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "linux/amd64":
		return "x86_64-unknown-linux-musl"
	case "linux/arm64":
		return "aarch64-unknown-linux-musl"
	case "darwin/arm64":
		return "aarch64-apple-darwin"
	case "darwin/amd64":
		return "x86_64-apple-darwin"
	}
	return ""
}

// release is the part of GitHub's release the installer reads.
type release struct {
	Tag    string `json:"tag_name"`
	Assets []struct {
		Name   string `json:"name"`
		URL    string `json:"browser_download_url"`
		Digest string `json:"digest"`
	} `json:"assets"`
}

// Install downloads Codex's latest release for this machine, checks it
// against the sha256 digest the release publishes, and puts `codex` in
// the install folder, for this user and with no admin rights. With Codex
// installed already, it does nothing.
func (h *Harness) Install(ctx context.Context) (harness.Install, error) {
	i := &h.installer
	i.running.Lock()
	defer i.running.Unlock()
	if installed := h.Installed(ctx); installed.Installed {
		return installed, nil
	}
	ctx, cancel := context.WithTimeout(ctx, installWait)
	defer cancel()
	if err := i.install(ctx, target()); err != nil {
		return harness.Install{}, err
	}
	installed := h.Installed(ctx)
	if !installed.Installed {
		return installed, errors.New("Codex was installed, but can't be found")
	}
	return installed, nil
}

func (i *installer) install(ctx context.Context, target string) error {
	if target == "" {
		return fmt.Errorf("Codex has no release for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	releases := i.releases
	if releases == "" {
		releases = Releases
	}
	var latest release
	if err := getJSON(ctx, releases, &latest); err != nil {
		return fmt.Errorf("finding Codex's latest release: %w", err)
	}
	name := "codex-" + target + ".tar.gz"
	var url, digest string
	for _, asset := range latest.Assets {
		if asset.Name == name {
			url, digest = asset.URL, asset.Digest
		}
	}
	want, ok := strings.CutPrefix(digest, "sha256:")
	if url == "" || !ok || len(want) != 64 {
		return fmt.Errorf("Codex's release %s has no %s with a sha256 digest", latest.Tag, name)
	}
	archive, err := download(ctx, url)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", name, err)
	}
	sum := sha256.Sum256(archive)
	if got := hex.EncodeToString(sum[:]); got != strings.ToLower(want) {
		return fmt.Errorf("%s does not match its published checksum: not installed", name)
	}
	binary, err := extract(archive, "codex-"+target)
	if err != nil {
		return fmt.Errorf("unpacking %s: %w", name, err)
	}
	folder := i.folder()
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(folder, ".codex-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(binary); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Chmod(0o755); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), filepath.Join(folder, "codex"))
}

func getJSON(ctx context.Context, url string, into any) error {
	data, err := download(ctx, url)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, into)
}

func download(ctx context.Context, url string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxDownload+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxDownload {
		return nil, errors.New("too large")
	}
	return data, nil
}

// extract is the file named name, or ending in /name, in a .tar.gz.
func extract(archive []byte, name string) ([]byte, error) {
	gz, err := gzip.NewReader(strings.NewReader(string(archive)))
	if err != nil {
		return nil, err
	}
	reader := tar.NewReader(gz)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("no %s in it", name)
		}
		if err != nil {
			return nil, err
		}
		if header.Typeflag == tar.TypeReg && (header.Name == name || strings.HasSuffix(header.Name, "/"+name)) {
			return io.ReadAll(io.LimitReader(reader, maxDownload))
		}
	}
}

// signing is the sign-in under way: `codex login --device-auth`, which
// gives an address and a one-time code the person types in there, and
// ends once they have.
type signing struct {
	starting sync.Mutex
	mu       sync.Mutex
	command  *exec.Cmd
	ended    chan struct{}
	output   *lockedText
}

// lockedText is text written by one goroutine and read by another.
type lockedText struct {
	mu   sync.Mutex
	text strings.Builder
}

func (t *lockedText) add(line string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.text.WriteString(line + "\n")
}

func (t *lockedText) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.text.String()
}

// end kills the sign-in under way, if any.
func (s *signing) end() {
	s.mu.Lock()
	command, ended := s.command, s.ended
	s.command = nil
	s.mu.Unlock()
	if command != nil {
		_ = killGroup(command)
		<-ended
	}
}

// deviceURL and deviceCode are what `codex login --device-auth` prints.
var (
	deviceURL  = regexp.MustCompile(`https://\S+`)
	deviceCode = regexp.MustCompile(`\b[A-Z0-9]{4}-[A-Z0-9]{4,6}\b`)
)

// StartSignIn starts a device sign-in in the harness's own Codex folder
// and returns its address and code: the person opens the address, signs in
// to ChatGPT and types the code. A sign-in under way is ended first.
func (h *Harness) StartSignIn(ctx context.Context) (harness.SignInStart, error) {
	s := &h.signing
	s.starting.Lock()
	defer s.starting.Unlock()
	s.end()
	program, installed := findProgram(h.program, h.installer.folder())
	if !installed {
		return harness.SignInStart{}, errors.New("Codex isn't installed")
	}
	if err := os.MkdirAll(h.codexHome, 0o700); err != nil {
		return harness.SignInStart{}, err
	}
	command := exec.Command(program, "login", "--device-auth")
	command.Dir = h.codexHome
	command.Env = append(without(os.Environ(), signInVars...), "CODEX_HOME="+h.codexHome)
	ownGroup(command)
	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		return harness.SignInStart{}, err
	}
	command.Stdout, command.Stderr = writeEnd, writeEnd
	err = command.Start()
	writeEnd.Close()
	if err != nil {
		readEnd.Close()
		return harness.SignInStart{}, fmt.Errorf("starting codex login: %w", err)
	}
	ended := make(chan struct{})
	output := &lockedText{}
	found := make(chan harness.SignInStart, 1)
	go func() {
		defer readEnd.Close()
		scanner := bufio.NewScanner(readEnd)
		var start harness.SignInStart
		sent := false
		for scanner.Scan() {
			line := stripEscapes(scanner.Text())
			output.add(line)
			if start.URL == "" {
				start.URL = deviceURL.FindString(line)
			}
			if start.Code == "" {
				start.Code = deviceCode.FindString(line)
			}
			if !sent && start.URL != "" && start.Code != "" {
				found <- start
				sent = true
			}
		}
	}()
	go func() {
		_ = command.Wait()
		close(ended)
	}()
	expiry := time.AfterFunc(signInLifetime, func() { _ = killGroup(command) })
	go func() { <-ended; expiry.Stop() }()
	wait := time.NewTimer(signInStart)
	defer wait.Stop()
	select {
	case start := <-found:
		s.mu.Lock()
		s.command, s.ended, s.output = command, ended, output
		s.mu.Unlock()
		return start, nil
	case <-ended:
		return harness.SignInStart{}, fmt.Errorf("codex login ended before it gave an address: %s", lastLine(output.String()))
	case <-wait.C:
	case <-ctx.Done():
	}
	_ = killGroup(command)
	<-ended
	return harness.SignInStart{}, errors.New("codex login gave no address and code in time")
}

// FinishSignIn waits for the device sign-in under way to finish at the
// page, and returns the sign-in. It takes no code: the person typed it
// there.
func (h *Harness) FinishSignIn(ctx context.Context, _ string) (harness.Auth, error) {
	s := &h.signing
	s.mu.Lock()
	command, ended, output := s.command, s.ended, s.output
	s.mu.Unlock()
	if command == nil {
		if auth := h.Auth(); auth.SignedIn {
			return auth, nil
		}
		return harness.Auth{}, errors.New("no sign-in is under way: start one again")
	}
	select {
	case <-ended:
	case <-ctx.Done():
		return harness.Auth{}, ctx.Err()
	}
	s.mu.Lock()
	if s.command == command {
		s.command = nil
	}
	s.mu.Unlock()
	if command.ProcessState == nil || !command.ProcessState.Success() || !signedIn(h.codexHome) {
		return harness.Auth{}, fmt.Errorf("the sign-in did not finish: %s", lastLine(output.String()))
	}
	return h.Auth(), nil
}

// Connectors: Codex brings none of the person's own.
func (*Harness) Connectors(context.Context) ([]string, error) { return nil, nil }

var escapes = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

func stripEscapes(s string) string { return escapes.ReplaceAllString(s, "") }

// lastLine is output's last line that says something, with any one-time
// code taken out.
func lastLine(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return deviceCode.ReplaceAllString(line, "(code)")
		}
	}
	return "it said nothing"
}
