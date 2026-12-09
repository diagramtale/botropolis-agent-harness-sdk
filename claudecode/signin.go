package claudecode

// Signing Claude Code in from a chat app, with no terminal.
// `claude auth login`, run through pipes, prints
//
//	Opening browser to sign in…
//	If the browser didn't open, visit: https://claude.com/cai/oauth/authorize?…
//	Paste code here if prompted >
//
// and waits on its standard input for the code the page gives. The secret
// the code is exchanged against lives in that one process, so it is held
// between StartSignIn, which returns the address, and FinishSignIn, which
// hands it the code. The sign-in is then confirmed with `claude auth
// status --json`, never assumed.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// The bounds of a sign-in.
const (
	// signInAddressWait is how long the address is waited for: Claude
	// Code prints it at once.
	signInAddressWait = 30 * time.Second
	// signInLifetime is how long a started sign-in waits for its code:
	// enough to open the page on a phone and copy the code back.
	signInLifetime = 10 * time.Minute
	// signInExchangeWait bounds the exchange once the code is handed over.
	signInExchangeWait = time.Minute
	// statusWait bounds `claude auth status`.
	statusWait = 15 * time.Second
	// signInOutputBudget caps what is kept of the process's output.
	signInOutputBudget = 16 * 1024
	// complaintBudget caps the line of its output put in an error.
	complaintBudget = 200
)

// signInPrompt is where Claude Code stops for the code, with no newline
// after it: a refused code reads "Paste code here if prompted > OAuth
// error: invalid_grant".
const signInPrompt = "Paste code"

// codePlaceholder stands in for the code wherever the process repeated
// it: the code is never passed on.
const codePlaceholder = "<the code>"

// signInAddress finds the address Claude Code prints, by its scheme, as
// the sentence around it changes between versions.
var signInAddress = regexp.MustCompile(`https://\S+`)

// signIn is the sign-in waiting for its code: one at a time.
type signIn struct {
	// starting lets one StartSignIn run at a time.
	starting sync.Mutex

	mu      sync.Mutex
	waiting *attempt
}

// attempt is one `claude auth login` process.
type attempt struct {
	command *exec.Cmd
	// input is its standard input, held open: closing it would end the
	// wait for the code.
	input io.WriteCloser
	// ended is closed once the process has exited and its output is read.
	ended  chan struct{}
	expiry *time.Timer

	mu     sync.Mutex
	output []byte
}

// env is Claude Code's environment for signing in its configuration: no
// token, which would stand in for the login.
func (l Launcher) signInEnv() []string {
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == tokenEnv || name == "ANTHROPIC_API_KEY" || name == "ANTHROPIC_AUTH_TOKEN" || name == "CLAUDE_CONFIG_DIR" {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "CLAUDE_CONFIG_DIR="+l.ConfigDir)
}

// StartSignIn starts `claude auth login` and returns the address it
// prints, the sign-in then waiting for its code. One waiting is ended
// first.
func (h *Harness) StartSignIn(ctx context.Context) (harness.SignInStart, error) {
	s := &h.signing
	s.starting.Lock()
	defer s.starting.Unlock()
	s.end()
	program, found := findProgram(h.Program)
	if !found {
		return harness.SignInStart{}, errors.New("Claude Code isn't installed")
	}
	if err := os.MkdirAll(h.ConfigDir, 0o700); err != nil {
		return harness.SignInStart{}, err
	}
	command := exec.Command(program, "auth", "login")
	command.Dir = h.ConfigDir
	command.Env = h.signInEnv()
	ownGroup(command)
	// One pipe for both streams, so the address and any complaint come
	// in the order written.
	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		return harness.SignInStart{}, err
	}
	input, err := command.StdinPipe()
	if err != nil {
		readEnd.Close()
		writeEnd.Close()
		return harness.SignInStart{}, err
	}
	command.Stdout, command.Stderr = writeEnd, writeEnd
	err = command.Start()
	writeEnd.Close()
	if err != nil {
		input.Close()
		readEnd.Close()
		return harness.SignInStart{}, fmt.Errorf("starting claude auth login: %w", err)
	}
	a := &attempt{command: command, input: input, ended: make(chan struct{})}
	printed := make(chan string, 1)
	read := make(chan struct{})
	go func() {
		a.read(readEnd, printed)
		close(read)
	}()
	go func() {
		_ = command.Wait()
		select {
		case <-read:
		case <-time.After(time.Second):
		}
		readEnd.Close()
		close(a.ended)
		s.forget(a)
	}()
	wait := time.NewTimer(signInAddressWait)
	defer wait.Stop()
	var address string
	select {
	case address = <-printed:
	case <-a.ended:
		return harness.SignInStart{}, fmt.Errorf("claude auth login ended without an address: %s", a.complaint(""))
	case <-wait.C:
		a.kill()
		return harness.SignInStart{}, fmt.Errorf("claude auth login printed no address within %s", signInAddressWait)
	case <-ctx.Done():
		a.kill()
		return harness.SignInStart{}, ctx.Err()
	}
	s.mu.Lock()
	select {
	case <-a.ended:
		// It ended as soon as it printed the address: forget has run
		// already, so it is not held.
		s.mu.Unlock()
		return harness.SignInStart{}, fmt.Errorf("claude auth login ended before its code came: %s", a.complaint(""))
	default:
	}
	a.expiry = time.AfterFunc(signInLifetime, func() {
		if s.take(a) {
			a.kill()
			log.Printf("a sign-in expired before its code came, after %s", signInLifetime)
		}
	})
	s.waiting = a
	s.mu.Unlock()
	log.Printf("a sign-in was started")
	return harness.SignInStart{URL: address, NeedsCode: true}, nil
}

// FinishSignIn hands code to the sign-in waiting for one and confirms the
// account with `claude auth status`. The waiting sign-in is used up,
// whether the code is taken or not. The code is never logged, nor part of
// an error.
func (h *Harness) FinishSignIn(ctx context.Context, code string) (harness.Auth, error) {
	s := &h.signing
	s.mu.Lock()
	a := s.waiting
	s.waiting = nil
	if a != nil {
		a.expiry.Stop()
	}
	s.mu.Unlock()
	if a == nil {
		return harness.Auth{}, fmt.Errorf("no sign-in is waiting for a code: start one again (one waits %s)", signInLifetime)
	}
	defer a.kill()
	code = strings.TrimSpace(code)
	if _, err := io.WriteString(a.input, code+"\n"); err != nil {
		<-a.ended
		return harness.Auth{}, fmt.Errorf("the sign-in ended before its code came: %s", a.complaint(code))
	}
	wait := time.NewTimer(signInExchangeWait)
	defer wait.Stop()
	select {
	case <-a.ended:
	case <-wait.C:
		return harness.Auth{}, fmt.Errorf("the sign-in did not finish within %s: %s", signInExchangeWait, a.complaint(code))
	case <-ctx.Done():
		return harness.Auth{}, ctx.Err()
	}
	if a.command.ProcessState == nil || !a.command.ProcessState.Success() {
		if !a.asked() {
			// It ended before it asked for the code: the code never
			// reached it, whenever it ended.
			return harness.Auth{}, fmt.Errorf("the sign-in ended before its code came: %s", a.complaint(code))
		}
		return harness.Auth{}, fmt.Errorf("the code was refused: %s", a.complaint(code))
	}
	status, ok := h.authStatus(ctx)
	if !ok {
		return harness.Auth{}, errors.New("the sign-in finished, but claude auth status could not be read")
	}
	if !status.LoggedIn {
		return harness.Auth{}, errors.New("the sign-in finished, but Claude Code still reads signed out")
	}
	log.Printf("Claude Code was signed in")
	who := status.Email
	if who == "" {
		who = "an account it did not name"
	}
	return harness.Auth{SignedIn: true, Who: who + " (claude.ai login)"}, nil
}

// authStatus is `claude auth status --json`, read whatever its exit
// status, as a signed-out one may exit with an error and still say so.
type authStatus struct {
	LoggedIn bool   `json:"loggedIn"`
	Email    string `json:"email"`
}

func (h *Harness) authStatus(ctx context.Context) (authStatus, bool) {
	ctx, cancel := context.WithTimeout(ctx, statusWait)
	defer cancel()
	command := exec.CommandContext(ctx, h.program(), "auth", "status", "--json")
	command.Env = h.signInEnv()
	out, _ := command.Output()
	var status authStatus
	if json.Unmarshal(out, &status) != nil {
		return authStatus{}, false
	}
	return status, true
}

// end ends the sign-in waiting, if one is.
func (s *signIn) end() {
	s.mu.Lock()
	a := s.waiting
	s.waiting = nil
	if a != nil {
		a.expiry.Stop()
	}
	s.mu.Unlock()
	if a != nil {
		a.kill()
	}
}

// take stops holding a when it is the one waiting, and says whether it
// was.
func (s *signIn) take(a *attempt) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting != a {
		return false
	}
	s.waiting = nil
	return true
}

// forget stops holding a, which exited by itself.
func (s *signIn) forget(a *attempt) {
	if s.take(a) && a.expiry != nil {
		a.expiry.Stop()
	}
}

// kill ends the process with what it started, unless it has exited: an
// exited group's number may be another's by now.
func (a *attempt) kill() {
	select {
	case <-a.ended:
		return
	default:
	}
	_ = killGroup(a.command)
}

// asked is whether the process asked for the code.
func (a *attempt) asked() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Contains(string(a.output), signInPrompt)
}

// read keeps the output, and sends the address once it has come whole,
// ended by a newline.
func (a *attempt) read(from io.Reader, found chan<- string) {
	buffer := make([]byte, 4096)
	announced := false
	for {
		n, err := from.Read(buffer)
		if n > 0 {
			a.mu.Lock()
			if len(a.output) < signInOutputBudget {
				a.output = append(a.output, buffer[:n]...)
			}
			seen := string(a.output)
			a.mu.Unlock()
			if !announced {
				if where := signInAddress.FindStringIndex(seen); where != nil && strings.Contains(seen[where[1]:], "\n") {
					announced = true
					found <- seen[where[0]:where[1]]
				}
			}
		}
		if err != nil {
			return
		}
	}
}

// complaint is the last line of the output that says anything, without
// the prompt, and with code replaced wherever it was repeated.
func (a *attempt) complaint(code string) string {
	a.mu.Lock()
	seen := withoutCode(string(a.output), code)
	a.mu.Unlock()
	lines := strings.Split(strings.ReplaceAll(seen, "\r", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, signInPrompt) {
			_, line, _ = strings.Cut(line, ">")
			line = strings.TrimSpace(line)
		}
		if line == "" {
			continue
		}
		if runes := []rune(line); len(runes) > complaintBudget {
			return string(runes[:complaintBudget]) + "…"
		}
		return line
	}
	return "it said nothing"
}

// withoutCode is said with every copy of code replaced, and of each part
// of a code written `<code>#<state>`.
func withoutCode(said string, code string) string {
	code = strings.TrimSpace(code)
	if code == "" {
		return said
	}
	said = strings.ReplaceAll(said, code, codePlaceholder)
	for _, part := range strings.Split(code, "#") {
		if part != "" {
			said = strings.ReplaceAll(said, part, codePlaceholder)
		}
	}
	return said
}
