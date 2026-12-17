package wire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// Launcher is a harness program to start: its command line, and where
// and how it runs.
type Launcher struct {
	// Command is the program and its arguments.
	Command []string
	// Dir is the folder it runs in; the host's when empty.
	Dir string
	// Env is added to the host's environment for it.
	Env []string
	// Stderr takes what it writes to its standard error, for the host's
	// log; discarded when nil.
	Stderr io.Writer
}

// The time limits of a Client's calls.
const (
	// CallTimeout bounds a call besides run and probe: one the contract
	// gives no context, such as auth, which must not hang the host.
	CallTimeout = 30 * time.Second
	// CancelGrace is how long a cancelled turn's run may take to answer
	// before Run gives up on it.
	CancelGrace = 10 * time.Second
	// StopGrace is how long Close waits for the program to end once its
	// input is closed, before it is killed.
	StopGrace = 5 * time.Second
)

// Client is a harness program, started by Start, as a harness.Harness.
// The host's gate (harness.Options.Gate) answers its decide calls.
type Client struct {
	conn    *conn
	command *exec.Cmd
	stdin   io.Closer
	gate    harness.Gate
	stderr  *tail
	name    string
	exited  chan struct{}

	mu    sync.Mutex
	turns map[string]func(harness.Answer)
	next  int
}

var (
	_ harness.Harness       = (*Client)(nil)
	_ harness.Setup         = (*Client)(nil)
	_ harness.SignInChooser = (*Client)(nil)
)

// Start starts the harness program launcher names and opens the contract
// with options: it fails, and the program is stopped, when the program
// cannot start, ends, or refuses init, as when it speaks another
// protocol.
func Start(ctx context.Context, launcher Launcher, options harness.Options) (*Client, error) {
	if len(launcher.Command) == 0 || launcher.Command[0] == "" {
		return nil, errors.New("wire: the harness program has no command line")
	}
	name := launcher.Command[0]
	command := exec.Command(name, launcher.Command[1:]...)
	command.Dir = launcher.Dir
	// A child the program left holding its standard error must not keep
	// the host waiting for it.
	command.WaitDelay = 2 * time.Second
	command.Env = append(os.Environ(), launcher.Env...)
	stderr := &tail{}
	command.Stderr = stderr
	if launcher.Stderr != nil {
		command.Stderr = io.MultiWriter(stderr, launcher.Stderr)
	}
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := command.Start(); err != nil {
		return nil, fmt.Errorf("starting the harness %s: %w", name, err)
	}
	c := &Client{command: command, stdin: stdin, gate: options.Gate, stderr: stderr, name: name, exited: make(chan struct{}), turns: map[string]func(harness.Answer){}}
	c.conn = newConn(stdin, handler{request: c.handle, notify: c.notified})
	go c.conn.read(stdout, func(error) error {
		waitErr := command.Wait()
		close(c.exited)
		said := c.stderr.String()
		if said == "" {
			said = "it said nothing"
		}
		if waitErr == nil {
			waitErr = errors.New("it ended")
		}
		return fmt.Errorf("the harness %s ended (%v): %s", name, waitErr, said)
	})
	var result initResult
	options.Gate = nil
	err = c.conn.call(ctx, methodInit, initParams{Protocol: Protocol, Options: options}, &result)
	if err == nil && result.Protocol != Protocol {
		err = fmt.Errorf("the host speaks harness wire protocol %d, the harness %d", Protocol, result.Protocol)
	}
	if err != nil {
		// A program that ended before it read the request fails its write
		// (a broken pipe): what it said as it ended says why.
		if errors.Is(err, syscall.EPIPE) || errors.Is(err, os.ErrClosed) {
			// done closes once the pipe's end, with what the program said,
			// is set.
			select {
			case <-c.conn.done:
			case <-time.After(StopGrace):
			}
			if ended := c.conn.err(); ended != nil {
				err = ended
			}
		}
		_ = c.Close()
		return nil, fmt.Errorf("starting the harness %s: %w", name, err)
	}
	return c, nil
}

// Exited is closed once the program has ended.
func (c *Client) Exited() <-chan struct{} { return c.exited }

// Err is why the pipe ended, such as the program dying, with what it said;
// nil while it is open.
func (c *Client) Err() error { return c.conn.err() }

// Close ends the program: its input closes, and it is killed if it has
// not ended StopGrace later.
func (c *Client) Close() error {
	_ = c.stdin.Close()
	select {
	case <-c.exited:
	case <-time.After(StopGrace):
		_ = c.command.Process.Kill()
		<-c.exited
	}
	return nil
}

// handle answers the program's requests: decide, the host's gate.
func (c *Client) handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method != methodDecide {
		return nil, noMethod(method)
	}
	var call harness.ToolCall
	if err := decode(method, params, &call); err != nil {
		return nil, err
	}
	if c.gate == nil {
		return harness.Decision{Reason: "the gate could not be reached"}, nil
	}
	return c.gate.Decide(ctx, call), nil
}

// notified takes the program's answer notifications to their turn.
func (c *Client) notified(method string, params json.RawMessage) {
	if method != methodAnswer {
		return
	}
	var answer answerParams
	if json.Unmarshal(params, &answer) != nil {
		return
	}
	c.mu.Lock()
	onAnswer := c.turns[answer.Turn]
	c.mu.Unlock()
	if onAnswer != nil {
		onAnswer(answer.Answer)
	}
}

// Run runs the turn in the program. Its steered messages go by steer, its
// answers come back by answer; ctx ending cancels the turn there.
func (c *Client) Run(ctx context.Context, turn harness.Turn) (harness.Result, error) {
	c.mu.Lock()
	c.next++
	id := "t" + strconv.Itoa(c.next)
	if turn.OnAnswer != nil {
		c.turns[id] = turn.OnAnswer
	}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.turns, id)
		c.mu.Unlock()
	}()
	if turn.Steering != nil {
		// The prompt goes with run; each later message by steer, taken
		// once the program's turn has started taking them.
		err := turn.Steering.Attach(func(message string, text string) error {
			if message == harness.PromptID {
				return nil
			}
			var taken bool
			callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
			defer cancel()
			if err := c.conn.call(callCtx, methodSteer, steerParams{Turn: id, ID: message, Text: text}, &taken); err != nil {
				return err
			}
			if !taken {
				return harness.ErrClosed
			}
			return nil
		}, turn.Prompt)
		if err != nil {
			return harness.Result{}, err
		}
		defer turn.Steering.Detach()
	}
	reply, request, err := c.conn.start(methodRun, toParams(id, turn))
	if err != nil {
		return harness.Result{}, err
	}
	var result harness.Result
	select {
	case m, ok := <-reply:
		err = c.conn.finish(m, ok, methodRun, &result)
	case <-ctx.Done():
		_ = c.conn.notify(methodCancel, turnRef{Turn: id})
		select {
		case m, ok := <-reply:
			err = c.conn.finish(m, ok, methodRun, &result)
			if err == nil {
				return result, nil
			}
		case <-time.After(CancelGrace):
			c.conn.forget(request)
		}
		return harness.Result{}, ctx.Err()
	}
	if err != nil {
		return harness.Result{}, err
	}
	return result, nil
}

// quick makes a call the contract gives no context, within CallTimeout.
func (c *Client) quick(method string, params any, result any) error {
	ctx, cancel := context.WithTimeout(context.Background(), CallTimeout)
	defer cancel()
	return c.conn.call(ctx, method, params, result)
}

// Started asks the program; false when it does not answer.
func (c *Client) Started() bool {
	var started bool
	_ = c.quick(methodStarted, struct{}{}, &started)
	return started
}

// Forget asks the program to end the conversation.
func (c *Client) Forget() error {
	return c.quick(methodForget, struct{}{}, nil)
}

// Auth asks the program; not signed in, saying why, when it does not
// answer.
func (c *Client) Auth() harness.Auth {
	var auth harness.Auth
	if err := c.quick(methodAuth, struct{}{}, &auth); err != nil {
		return harness.Auth{SignIn: "The harness " + c.name + " is not answering: " + err.Error()}
	}
	return auth
}

// Capabilities asks the program; none when it does not answer.
func (c *Client) Capabilities() harness.Capabilities {
	var capabilities harness.Capabilities
	_ = c.quick(methodCapabilities, struct{}{}, &capabilities)
	return capabilities
}

// Protected asks the program; nothing when it does not answer, which
// leaves only the host's own protection.
func (c *Client) Protected() harness.Protected {
	var protected harness.Protected
	_ = c.quick(methodProtected, struct{}{}, &protected)
	return protected
}

// Probe asks the program to put call through its own path to the gate.
func (c *Client) Probe(ctx context.Context, call harness.ToolCall) (harness.Decision, error) {
	var decision harness.Decision
	err := c.conn.call(ctx, methodProbe, probeParams{Call: call}, &decision)
	return decision, err
}

// A Client is a harness.Setup whatever its program: harness.SetupOf
// takes it only when the program's Capabilities say it has Setup, and a
// program without it answers each call with an error.

// Installed asks the program; not installed when it does not answer.
func (c *Client) Installed(ctx context.Context) harness.Install {
	var install harness.Install
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	_ = c.conn.call(ctx, methodSetupInstalled, struct{}{}, &install)
	return install
}

// Install asks the program to install its agent, for as long as ctx
// lets it.
func (c *Client) Install(ctx context.Context) (harness.Install, error) {
	var install harness.Install
	err := c.conn.call(ctx, methodSetupInstall, struct{}{}, &install)
	return install, err
}

// StartSignIn asks the program to start a sign-in.
func (c *Client) StartSignIn(ctx context.Context) (harness.SignInStart, error) {
	var start harness.SignInStart
	err := c.conn.call(ctx, methodSetupSignIn, struct{}{}, &start)
	return start, err
}

// SignInChoices asks the program for the accounts its agent can sign in
// to; none when it offers no choice or does not answer.
func (c *Client) SignInChoices(ctx context.Context) []harness.SignInChoice {
	var choices []harness.SignInChoice
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	if err := c.conn.call(ctx, methodSetupChoices, struct{}{}, &choices); err != nil {
		return nil
	}
	return choices
}

// StartSignInWith asks the program to start signing in to the account
// choice names.
func (c *Client) StartSignInWith(ctx context.Context, choice string) (harness.SignInStart, error) {
	var start harness.SignInStart
	err := c.conn.call(ctx, methodSetupSignIn, signInParams{Choice: choice}, &start)
	return start, err
}

// FinishSignIn hands the program the code.
func (c *Client) FinishSignIn(ctx context.Context, code string) (harness.Auth, error) {
	var auth harness.Auth
	err := c.conn.call(ctx, methodSetupFinish, finishParams{Code: code}, &auth)
	return auth, err
}

// Connectors asks the program.
func (c *Client) Connectors(ctx context.Context) ([]string, error) {
	var connectors []string
	err := c.conn.call(ctx, methodSetupConnectors, struct{}{}, &connectors)
	return connectors, err
}

// Naming is the program's naming, asked of it call by call.
func (c *Client) Naming() harness.Naming { return naming{c} }

// naming asks the program how it names tools. A call it cannot read is
// Other, which the gate judges by name alone.
type naming struct{ c *Client }

func (n naming) Call(name string, input json.RawMessage, cwd string) harness.ToolCall {
	call := harness.ToolCall{Name: name, Input: input, Cwd: cwd, Kind: harness.Other}
	_ = n.c.quick(methodNamingCall, namingCallParams{Name: name, Input: input, Cwd: cwd}, &call)
	return call
}

func (n naming) Name(server string, action string) string {
	var name string
	_ = n.c.quick(methodNamingName, namingNameParams{Server: server, Action: action}, &name)
	return name
}

func (n naming) Shell(command string) (string, json.RawMessage) {
	var shell shellResult
	_ = n.c.quick(methodNamingShell, namingShellParams{Command: command}, &shell)
	return shell.Name, shell.Input
}

// tail keeps the last of what the program wrote to its standard error,
// for the error saying why it ended.
type tail struct {
	mu   sync.Mutex
	data []byte
}

const tailSize = 4096

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if len(t.data) > tailSize {
		t.data = t.data[len(t.data)-tailSize:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.data))
}
