package opencode

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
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
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// Version is the OpenCode release Install installs: the one this
// harness's lockdown was checked against.
const Version = "2.5.1"

// Release is that release on GitHub's API: its assets, each with its
// sha256 digest.
const Release = "https://api.github.com/repos/sst/opencode/releases/tags/v" + Version

// The bounds of an install and a sign-in.
const (
	installWait    = 15 * time.Minute
	versionWait    = 15 * time.Second
	signInStart    = time.Minute
	signInLifetime = 15 * time.Minute
)

// maxDownload bounds the archive Install downloads, and the program in it.
const maxDownload = 768 << 20

// installer installs OpenCode, one install at a time.
type installer struct {
	releases string
	dir      string
	running  sync.Mutex
}

// folder is where Install puts `opencode`.
func (i *installer) folder() string {
	if i.dir != "" {
		return i.dir
	}
	user, _ := os.UserHomeDir()
	return filepath.Join(user, ".opencode-harness", "bin")
}

// opencodeBins are where `opencode` is found besides the PATH: where
// Install puts it, and where OpenCode's own installers do.
func opencodeBins(installDir string) []string {
	user, _ := os.UserHomeDir()
	return []string{filepath.Join(installDir, "opencode"), filepath.Join(user, ".opencode", "bin", "opencode"), "/opt/homebrew/bin/opencode", "/usr/local/bin/opencode"}
}

// findProgram is the `opencode` program: a path as it is, else the one
// Install put in its folder, else name on the PATH, else where
// OpenCode's installers put it.
func findProgram(name, installDir string) (string, bool) {
	if name == "" {
		name = "opencode"
	}
	if strings.ContainsRune(name, filepath.Separator) {
		return name, executable(name)
	}
	if name == "opencode" && executable(filepath.Join(installDir, "opencode")) {
		return filepath.Join(installDir, "opencode"), true
	}
	if path, err := exec.LookPath(name); err == nil {
		return path, true
	}
	if name == "opencode" {
		for _, candidate := range opencodeBins(installDir) {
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

// version is `opencode --version`'s, such as "2.5.1"; empty when it says
// none.
func version(ctx context.Context, program string) string {
	ctx, cancel := context.WithTimeout(ctx, versionWait)
	defer cancel()
	out, err := exec.CommandContext(ctx, program, "--version").Output()
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return ""
	}
	v := strings.TrimPrefix(fields[len(fields)-1], "v")
	if !regexp.MustCompile(`^\d+\.\d+`).MatchString(v) {
		return ""
	}
	return v
}

// Installed says whether `opencode` is found, and its version.
func (h *Harness) Installed(ctx context.Context) harness.Install {
	program, found := findProgram(h.program, h.installer.folder())
	if !found {
		return harness.Install{}
	}
	name := "OpenCode"
	if v := version(ctx, program); v != "" {
		name += " " + v
	}
	return harness.Install{Installed: true, Program: name}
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

// Install downloads OpenCode's release (Version) for this machine, checks
// it against the sha256 digest the release publishes, and puts `opencode`
// in the install folder, for this user and with no admin rights. With
// OpenCode installed already, it does nothing.
func (h *Harness) Install(ctx context.Context) (harness.Install, error) {
	i := &h.installer
	i.running.Lock()
	defer i.running.Unlock()
	if installed := h.Installed(ctx); installed.Installed {
		return installed, nil
	}
	ctx, cancel := context.WithTimeout(ctx, installWait)
	defer cancel()
	if err := i.install(ctx, target); err != nil {
		return harness.Install{}, err
	}
	installed := h.Installed(ctx)
	if !installed.Installed {
		return installed, errors.New("OpenCode was installed, but can't be found")
	}
	return installed, nil
}

func (i *installer) install(ctx context.Context, name string) error {
	if name == "" {
		return errors.New("OpenCode has no release for this system")
	}
	releases := i.releases
	if releases == "" {
		releases = Release
	}
	var published release
	if err := getJSON(ctx, releases, &published); err != nil {
		return fmt.Errorf("finding OpenCode's release: %w", err)
	}
	var url, digest string
	for _, a := range published.Assets {
		if a.Name == name {
			url, digest = a.URL, a.Digest
		}
	}
	want, ok := strings.CutPrefix(digest, "sha256:")
	if url == "" || !ok || len(want) != 64 {
		return fmt.Errorf("OpenCode's release %s has no %s with a sha256 digest", published.Tag, name)
	}
	archive, err := download(ctx, url)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", name, err)
	}
	sum := sha256.Sum256(archive)
	if got := hex.EncodeToString(sum[:]); got != strings.ToLower(want) {
		return fmt.Errorf("%s does not match its published checksum: not installed", name)
	}
	var binary []byte
	if strings.HasSuffix(name, ".zip") {
		binary, err = extractZip(archive, "opencode")
	} else {
		binary, err = extractTar(archive, "opencode")
	}
	if err != nil {
		return fmt.Errorf("unpacking %s: %w", name, err)
	}
	folder := i.folder()
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(folder, ".opencode-*")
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
	return os.Rename(temporary.Name(), filepath.Join(folder, "opencode"))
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

// extractTar is the file named name, or ending in /name, in a .tar.gz.
func extractTar(archive []byte, name string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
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
		if header.Typeflag == tar.TypeReg && path.Base(header.Name) == name {
			return io.ReadAll(io.LimitReader(reader, maxDownload))
		}
	}
}

// extractZip is the file named name, or ending in /name, in a .zip.
func extractZip(archive []byte, name string) ([]byte, error) {
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	for _, file := range reader.File {
		if file.Mode().IsRegular() && path.Base(file.Name) == name {
			opened, err := file.Open()
			if err != nil {
				return nil, err
			}
			defer opened.Close()
			return io.ReadAll(io.LimitReader(opened, maxDownload))
		}
	}
	return nil, fmt.Errorf("no %s in it", name)
}

// signInMethod is how `opencode auth login` signs in to one account with a
// device code: the person opens an address and types a code there.
type signInMethod struct {
	choice harness.SignInChoice
	args   []string
}

// signInMethods are the accounts the harness signs OpenCode in to, the
// first the one StartSignIn starts.
var signInMethods = []signInMethod{
	{harness.SignInChoice{ID: "chatgpt", Label: "ChatGPT"}, []string{"openai", "--method", "chatgpt-headless"}},
	{harness.SignInChoice{ID: "github-copilot", Label: "GitHub Copilot"}, []string{"github-copilot", "--method", "device", "--answer", "deploymentType=github.com"}},
	{harness.SignInChoice{ID: "opencode-zen", Label: "OpenCode Zen"}, []string{"opencode", "--method", "device"}},
}

// SignInChoices are the accounts OpenCode signs in to with a device code.
func (*Harness) SignInChoices(context.Context) []harness.SignInChoice {
	choices := make([]harness.SignInChoice, len(signInMethods))
	for i, method := range signInMethods {
		choices[i] = method.choice
	}
	return choices
}

// signing is the sign-in under way: `opencode auth login`, which gives an
// address and a one-time code the person types in there, and ends once
// they have.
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

// deviceURL and deviceCode are what `opencode auth login` prints.
var (
	deviceURL  = regexp.MustCompile(`https://\S+`)
	deviceCode = regexp.MustCompile(`\b[A-Z0-9]{4}-[A-Z0-9]{4,6}\b`)
)

// StartSignIn starts signing in to the first of SignInChoices.
func (h *Harness) StartSignIn(ctx context.Context) (harness.SignInStart, error) {
	return h.StartSignInWith(ctx, signInMethods[0].choice.ID)
}

// StartSignInWith starts a device sign-in to the account choice names,
// in the harness's own OpenCode folder, and returns its address and code:
// the person opens the address, signs in there and types the code. A
// sign-in under way is ended first.
func (h *Harness) StartSignInWith(ctx context.Context, choice string) (harness.SignInStart, error) {
	var method *signInMethod
	for i := range signInMethods {
		if signInMethods[i].choice.ID == choice {
			method = &signInMethods[i]
		}
	}
	if method == nil {
		return harness.SignInStart{}, fmt.Errorf("OpenCode offers no sign-in %q", choice)
	}
	s := &h.signing
	s.starting.Lock()
	defer s.starting.Unlock()
	s.end()
	program, installed := findProgram(h.program, h.installer.folder())
	if !installed {
		return harness.SignInStart{}, errors.New("OpenCode isn't installed")
	}
	if err := os.MkdirAll(h.data, 0o700); err != nil {
		return harness.SignInStart{}, err
	}
	command := exec.Command(program, append([]string{"auth", "login"}, method.args...)...)
	command.Dir = h.data
	command.Env = h.agentEnv()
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
		return harness.SignInStart{}, fmt.Errorf("starting opencode auth login: %w", err)
	}
	ended := make(chan struct{})
	output := &lockedText{}
	found := make(chan harness.SignInStart, 1)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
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
		<-readDone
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
		return harness.SignInStart{}, fmt.Errorf("opencode auth login ended before it gave an address: %s", lastLine(output.String()))
	case <-wait.C:
	case <-ctx.Done():
	}
	_ = killGroup(command)
	<-ended
	return harness.SignInStart{}, errors.New("opencode auth login gave no address and code in time")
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
	if command.ProcessState == nil || !command.ProcessState.Success() {
		return harness.Auth{}, fmt.Errorf("the sign-in did not finish: %s", lastLine(output.String()))
	}
	auth := h.Auth()
	if !auth.SignedIn {
		return harness.Auth{}, fmt.Errorf("the sign-in did not finish: %s", lastLine(output.String()))
	}
	return auth, nil
}

// Connectors: OpenCode brings none of the person's own.
func (*Harness) Connectors(context.Context) ([]string, error) { return nil, nil }

var escapes = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

func stripEscapes(s string) string { return escapes.ReplaceAllString(s, "") }

// lastLine is output's last line that says something, without the
// drawing OpenCode puts around it, and with any one-time code taken out.
func lastLine(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(strings.TrimLeft(lines[i], "│┌└◆◇◒◐◓◑●■▲ \t"))
		if line != "" && line != "Failed" && line != "Cancelled" {
			return deviceCode.ReplaceAllString(line, "(code)")
		}
	}
	return "it said nothing"
}
