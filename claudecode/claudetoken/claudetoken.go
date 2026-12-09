// Package claudetoken keeps a Claude sign-in: a long-lived token made by
// `claude setup-token`, in the macOS login Keychain, one per account
// name (a claude-harness profile, say). The harness reads it before each
// turn and gives Claude Code CLAUDE_CODE_OAUTH_TOKEN. Where there is no
// Keychain, there is no token.
package claudetoken

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Service is the Keychain item's service; its account is $USER.
const Service = "com.diagramtale.claude-harness.token"

// pattern is a whole token as `claude setup-token` prints it.
var pattern = regexp.MustCompile(`^sk-ant-oat[0-9]{2}-[A-Za-z0-9_-]+$`)

// Valid reports whether token looks like one `claude setup-token` makes.
func Valid(token string) bool { return pattern.MatchString(token) }

// Keychain is the login Keychain, through the security tool.
type Keychain struct {
	// Security is the security program; /usr/bin/security when empty.
	Security string
	// Account is the item's account, such as a profile's name; $USER
	// when empty.
	Account string
	// Timeout bounds a read: a locked Keychain or a stuck security must
	// not hang a turn. ReadTimeout when zero.
	Timeout time.Duration
}

// ReadTimeout is how long a read of the token may take before it counts
// as no token.
const ReadTimeout = 5 * time.Second

// stuck is whether the last read timed out, so it is logged once until a
// read works again.
var stuck atomic.Bool

func (k Keychain) program() string {
	if k.Security == "" {
		return "/usr/bin/security"
	}
	return k.Security
}

func (k Keychain) account() string {
	if k.Account == "" {
		return os.Getenv("USER")
	}
	return k.Account
}

// Read returns the token kept, or "" with no error when there is none. A
// read that takes longer than Timeout counts as none, logged once.
func (k Keychain) Read() (string, error) {
	if k.Security == "" && testing.Testing() {
		// No test reads the real login Keychain: a token set on the Mac
		// would reach a test's fake Claude.
		return "", errors.New("tests don't read the real Keychain: give a fake Security, or the launcher a fake Token")
	}
	timeout := k.Timeout
	if timeout == 0 {
		timeout = ReadTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, k.program(), "find-generic-password", "-s", Service, "-a", k.account(), "-w")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		if !stuck.Swap(true) {
			log.Printf("claude sign-in: reading the Keychain took over %v (locked?): no token until it answers", timeout)
		}
		return "", nil
	}
	stuck.Store(false)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", nil // no such item: not signed in this way
		}
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return "", nil // no Keychain here: no token
		}
		return "", fmt.Errorf("reading the Claude token from the Keychain: %w", err)
	}
	token := strings.TrimSpace(string(out))
	if !Valid(token) {
		return "", nil
	}
	return token, nil
}

// Store keeps token, replacing any earlier one. It goes to security on its
// standard input, never on a command line, where other processes could
// read it.
func (k Keychain) Store(token string) error {
	account := k.account()
	if !Valid(token) {
		return errors.New("that is not a Claude token: it starts sk-ant-oat")
	}
	if account == "" || strings.ContainsAny(account, "\"\\\n'") {
		return errors.New("the Keychain item's account holds a character security -i can't take")
	}
	cmd := exec.Command(k.program(), "-i")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -s \"%s\" -a \"%s\" -w \"%s\"\n", Service, account, token))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("security: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Read is the login Keychain's token, for Launcher.Token.
func Read() (string, error) { return Keychain{}.Read() }

// Setup is signing in with a token, step by step, each replaceable in
// tests.
type Setup struct {
	In  io.Reader
	Out io.Writer
	// SetupToken runs `claude setup-token` in the terminal, where the
	// person signs in.
	SetupToken func(ctx context.Context) error
	// Hide turns the terminal's echo off while the token is pasted, and
	// returns what turns it back on.
	Hide     func() func()
	Keychain interface{ Store(string) error }
}

// Run signs Claude in with a token, kept in Keychain.
func (s Setup) Run(ctx context.Context) error {
	fmt.Fprintln(s.Out, "Sign in with your claude.ai account in the browser Claude opens.")
	if err := s.SetupToken(ctx); err != nil {
		return fmt.Errorf("claude setup-token: %w", err)
	}
	fmt.Fprint(s.Out, "\nPaste the token it printed (sk-ant-oat…); it isn't shown: ")
	show := func() {}
	if s.Hide != nil {
		show = s.Hide()
	}
	line, err := bufio.NewReader(s.In).ReadString('\n')
	show()
	fmt.Fprintln(s.Out)
	if err != nil && line == "" {
		return errors.New("no token given")
	}
	token := strings.TrimSpace(line)
	if !Valid(token) {
		return errors.New("that is not a Claude token: it starts sk-ant-oat, as claude setup-token prints it")
	}
	if err := s.Keychain.Store(token); err != nil {
		return err
	}
	fmt.Fprintln(s.Out, "Claude is signed in.")
	return nil
}

// Terminal is Setup on this terminal, running claudeProgram.
func Terminal(claudeProgram string) Setup {
	return Setup{
		In:  os.Stdin,
		Out: os.Stdout,
		SetupToken: func(ctx context.Context) error {
			cmd := exec.CommandContext(ctx, claudeProgram, "setup-token")
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			return cmd.Run()
		},
		Hide: func() func() {
			stty := func(arg string) {
				cmd := exec.Command("/bin/stty", arg)
				cmd.Stdin = os.Stdin
				_ = cmd.Run()
			}
			stty("-echo")
			return func() { stty("echo") }
		},
		Keychain: Keychain{},
	}
}
