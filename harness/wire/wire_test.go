package wire_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/harnesstest"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/wire"
)

// modeEnv, set, makes this test binary a harness program, serving a Fake
// that behaves as the mode says.
const modeEnv = "WIRE_TEST_MODE"

func TestMain(m *testing.M) {
	if mode, ok := os.LookupEnv(modeEnv); ok {
		os.Exit(program(mode))
	}
	os.Exit(m.Run())
}

// program serves a Fake over standard input and output, its turns
// answered as mode says.
func program(mode string) int {
	if mode == "old" {
		// A program speaking another protocol.
		line, _ := bufio.NewReader(os.Stdin).ReadBytes('\n')
		var request struct{ ID int64 }
		_ = json.Unmarshal(line, &request)
		fmt.Printf(`{"jsonrpc":"2.0","id":%d,"result":{"protocol":99}}`+"\n", request.ID)
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 0
	}
	if mode == "silent-death" {
		fmt.Fprintln(os.Stderr, "no claude here")
		return 3
	}
	err := wire.Serve(context.Background(), os.Stdin, os.Stdout, func(_ context.Context, options harness.Options) (harness.Harness, error) {
		fake := &harnesstest.Fake{Gate: options.Gate, Names: harnesstest.Naming{HostServer: options.HostTools.Name}, Answer: harnesstest.StandIn}
		switch mode {
		case "options":
			// It says the options it was given, as its sign-in's Who, and
			// guards what guarded names.
			data, _ := json.Marshal(options)
			fake.SignInLine = string(data)
			fake.SignedOut = true
			fake.Guarded = guarded
		case "steer":
			// It waits for one message steered in, and gives each answer
			// as it comes.
			fake.Answer = func(ctx context.Context, turn harness.Turn, agent *harnesstest.Agent) (harness.Result, error) {
				for len(turn.Steering.Written()) < 2 {
					select {
					case <-ctx.Done():
						return harness.Result{}, ctx.Err()
					case <-time.After(10 * time.Millisecond):
					}
				}
				first := harness.Answer{Text: "first", Answered: []string{harness.PromptID}}
				turn.OnAnswer(first)
				second := harness.Answer{Text: "second", Answered: turn.Steering.Written()[1:]}
				turn.OnAnswer(second)
				return harness.Result{Text: "second", Answers: []harness.Answer{first, second}}, nil
			}
		case "setup":
			// Its agent is not installed and not signed in.
			fake.NotInstalled, fake.SignedOut, fake.SignInLine = true, true, "sign in"
			fake.SignInCode, fake.ConnectorNames = setupCode, []string{"Gmail"}
			fake.Choices = []harness.SignInChoice{{ID: "a", Label: "Account A"}, {ID: "b", Label: "Account B"}}
		case "no-setup":
			// A harness without Setup: only the contract's methods.
			fake.Lacks.Setup = true
			return struct{ harness.Harness }{fake}, nil
		case "hang":
			fake.Answer = func(ctx context.Context, turn harness.Turn, agent *harnesstest.Agent) (harness.Result, error) {
				<-ctx.Done()
				return harness.Result{Text: "cancelled"}, nil
			}
		case "die":
			// It asks the gate once, then dies, with a call still to make.
			fake.Answer = func(ctx context.Context, turn harness.Turn, agent *harnesstest.Agent) (harness.Result, error) {
				agent.Shell(ctx, "echo first")
				fmt.Fprintln(os.Stderr, "the agent crashed")
				os.Exit(3)
				return harness.Result{}, nil
			}
		}
		return fake, nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func start(t *testing.T, mode string, options harness.Options) (*wire.Client, error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c, err := wire.Start(context.Background(), wire.Launcher{Command: []string{self}, Env: []string{modeEnv + "=" + mode}}, options)
	if err == nil {
		t.Cleanup(func() { _ = c.Close() })
	}
	return c, err
}

// The contract holds over the pipe: a program serving the Fake conforms.
func TestTheWireConforms(t *testing.T) {
	harnesstest.Conformance(t, func(t *testing.T, options harness.Options, gate harness.Gate) harness.Harness {
		options.Gate = gate
		c, err := start(t, "standin", options)
		if err != nil {
			t.Fatal(err)
		}
		return c
	})
}

// A message steered in reaches the running turn, and each answer comes
// back as it is given, before Run returns.
func TestSteeringAndAnswersCrossThePipe(t *testing.T) {
	c, err := start(t, "steer", harness.Options{HostTools: harness.MCPServer{Name: "host"}})
	if err != nil {
		t.Fatal(err)
	}
	steering := &harness.Steering{}
	var mu sync.Mutex
	var answers []string
	done := make(chan harness.Result)
	go func() {
		result, err := c.Run(context.Background(), harness.Turn{Prompt: "hi", Steering: steering, OnAnswer: func(a harness.Answer) {
			mu.Lock()
			answers = append(answers, a.Text)
			mu.Unlock()
		}})
		if err != nil {
			t.Error(err)
		}
		done <- result
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !steering.Offer("m1", "and this") {
		if time.Now().After(deadline) {
			t.Fatal("the steered message was never taken")
		}
		time.Sleep(10 * time.Millisecond)
	}
	result := <-done
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(answers, []string{"first", "second"}) {
		t.Fatalf("answers as they came = %q", answers)
	}
	if !result.Answered(harness.PromptID) || !result.Answered("m1") || steering.Unanswered(result.Answers) {
		t.Fatalf("result = %+v, written %v", result, steering.Written())
	}
	if steering.Offer("m2", "late") {
		t.Fatal("a message was taken after the turn ended")
	}
}

// A turn whose context ends is cancelled in the program.
func TestACancelledTurnEnds(t *testing.T) {
	c, err := start(t, "hang", harness.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	began := time.Now()
	result, err := c.Run(ctx, harness.Turn{Prompt: "wait"})
	if err != nil || result.Text != "cancelled" {
		t.Fatalf("the cancelled turn: %+v, %v", result, err)
	}
	if took := time.Since(began); took > wire.CancelGrace {
		t.Fatalf("the cancelled turn took %v", took)
	}
	// The pipe still works after it.
	if !c.Capabilities().Steering {
		t.Fatal("the pipe broke with the cancelled turn")
	}
}

// A program that dies fails the turn with what it said, and a call it had
// not yet put to the gate is never allowed: it never reaches the gate.
func TestADeadProgramFailsTheTurn(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	gate := harnesstest.GateFunc(func(_ context.Context, call harness.ToolCall) harness.Decision {
		mu.Lock()
		seen = append(seen, call.Command)
		mu.Unlock()
		return harness.Decision{Allowed: true}
	})
	c, err := start(t, "die", harness.Options{Gate: gate})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Run(context.Background(), harness.Turn{Prompt: "go"})
	if err == nil || !strings.Contains(err.Error(), "the agent crashed") {
		t.Fatalf("err = %v", err)
	}
	select {
	case <-c.Exited():
	case <-time.After(5 * time.Second):
		t.Fatal("Exited not closed")
	}
	if c.Err() == nil {
		t.Fatal("no error once it died")
	}
	if d, err := c.Probe(context.Background(), harness.ToolCall{Kind: harness.Shell, Command: "echo later"}); err == nil && d.Allowed {
		t.Fatal("a call was allowed after the program died")
	}
	if auth := c.Auth(); auth.SignedIn || auth.SignIn == "" {
		t.Fatalf("auth of a dead program = %+v", auth)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(seen, []string{"echo first"}) {
		t.Fatalf("the gate saw %q", seen)
	}
}

// A program that will not start, or ends before init, says why.
func TestAProgramThatWillNotStart(t *testing.T) {
	if _, err := wire.Start(context.Background(), wire.Launcher{Command: []string{"/no/such/harness"}}, harness.Options{}); err == nil {
		t.Fatal("started a program that does not exist")
	}
	_, err := start(t, "silent-death", harness.Options{})
	if err == nil || !strings.Contains(err.Error(), "no claude here") {
		t.Fatalf("err = %v", err)
	}
}

// A program that ends before it reads the init request, so the host's
// write of it fails, still says what it said as it ended, not the broken
// pipe.
func TestAProgramThatEndsBeforeInitSaysWhy(t *testing.T) {
	// It closes its input at once, so the write fails, and ends a moment
	// later, saying why.
	launcher := wire.Launcher{Command: []string{"/bin/sh", "-c", "exec 0<&-; sleep 0.3; echo 'cannot find the agent' >&2; exit 1"}}
	// More than a pipe holds, so the write can't sit in its buffer.
	options := harness.Options{Instructions: strings.Repeat("x", 1<<20)}
	_, err := wire.Start(context.Background(), launcher, options)
	if err == nil || !strings.Contains(err.Error(), "cannot find the agent") {
		t.Fatalf("err = %v", err)
	}
}

// A protocol mismatch is refused both ways, naming both versions.
func TestAProtocolMismatchIsRefused(t *testing.T) {
	_, err := start(t, "old", harness.Options{})
	if err == nil || !strings.Contains(err.Error(), "protocol 1") || !strings.Contains(err.Error(), "99") {
		t.Fatalf("host side: err = %v", err)
	}

	hostOut, serverIn := io.Pipe()
	serverOut, hostIn := io.Pipe()
	go func() {
		_ = wire.Serve(context.Background(), hostOut, hostIn, func(context.Context, harness.Options) (harness.Harness, error) {
			return &harnesstest.Fake{}, nil
		})
	}()
	fmt.Fprintln(serverIn, `{"jsonrpc":"2.0","id":1,"method":"init","params":{"protocol":7,"options":{}}}`)
	line, err := bufio.NewReader(serverOut).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	_ = serverIn.Close()
	if !strings.Contains(line, `"error"`) || !strings.Contains(line, "protocol 7") || !strings.Contains(line, "this harness 1") {
		t.Fatalf("harness side: %s", line)
	}
}

// A cancel that comes before its run is in hand still ends the run.
func TestACancelBeforeItsRun(t *testing.T) {
	hostOut, serverIn := io.Pipe()
	serverOut, hostIn := io.Pipe()
	go func() {
		_ = wire.Serve(context.Background(), hostOut, hostIn, func(context.Context, harness.Options) (harness.Harness, error) {
			return &harnesstest.Fake{Answer: func(ctx context.Context, _ harness.Turn, _ *harnesstest.Agent) (harness.Result, error) {
				<-ctx.Done()
				return harness.Result{Text: "cancelled"}, nil
			}}, nil
		})
	}()
	defer serverIn.Close()
	replies := bufio.NewReader(serverOut)
	fmt.Fprintln(serverIn, `{"jsonrpc":"2.0","id":1,"method":"init","params":{"protocol":1,"options":{}}}`)
	if _, err := replies.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(serverIn, `{"jsonrpc":"2.0","method":"cancel","params":{"turn":"t1"}}`)
	fmt.Fprintln(serverIn, `{"jsonrpc":"2.0","id":2,"method":"run","params":{"id":"t1","prompt":"wait"}}`)
	line := make(chan string)
	go func() {
		l, _ := replies.ReadString('\n')
		line <- l
	}()
	select {
	case l := <-line:
		if !strings.Contains(l, "cancelled") {
			t.Fatalf("run answered %s", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run was not cancelled")
	}
}

// guarded is what the "options" harness protects: every field set.
var guarded = harness.Protected{NoRead: []string{"/h/token"}, NoExec: []string{"/bin/agent", "/opt/agent/versions"},
	NoWrite: []string{"/h"}, MayWrite: []string{"/h/memory"}, Names: []string{"agent"}, Unset: []string{"AGENT_TOKEN"},
	DenyNamed: map[string][]string{"/w": {".agent"}}}

// What the harness protects, its programs among it, reaches the host whole.
func TestTheProtectedCrossThePipe(t *testing.T) {
	c, err := start(t, "options", harness.Options{Home: "/h", WorkDir: "/w"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(c.Protected())
	if want, _ := json.Marshal(guarded); string(got) != string(want) {
		t.Fatalf("the host got %s, want %s", got, want)
	}
}

// The options cross the pipe whole, the gate aside.
func TestTheOptionsCrossThePipe(t *testing.T) {
	options := harness.Options{Home: "/h", WorkDir: "/w", Instructions: "be brief", Env: []string{"A=1"}, Connectors: true,
		HostTools: harness.MCPServer{Name: "host", Command: []string{"/bin/host", "mcp"}},
		Servers:   []harness.MCPServer{{Name: "slack", Command: []string{"/bin/host", "slack-mcp"}}},
		Agents:    []harness.Agent{{Name: "drafter", Prompt: "Write.", Tools: []string{"read"}}}}
	c, err := start(t, "options", options)
	if err != nil {
		t.Fatal(err)
	}
	var got harness.Options
	if err := json.Unmarshal([]byte(c.Auth().SignIn), &got); err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(options)
	if back, _ := json.Marshal(got); string(back) != string(want) {
		t.Fatalf("the harness got %s, want %s", back, want)
	}
}

// setupCode is the code the "setup" program's sign-in takes.
const setupCode = "c0de#state"

// Setup crosses the pipe: the host installs the agent, signs it in with
// a code, and reads its connectors.
func TestSetupCrossesThePipe(t *testing.T) {
	c, err := start(t, "setup", harness.Options{})
	if err != nil {
		t.Fatal(err)
	}
	setup, ok := harness.SetupOf(c)
	if !ok {
		t.Fatal("the host can't tell the harness has Setup")
	}
	ctx := context.Background()
	if got := setup.Installed(ctx); got.Installed {
		t.Fatalf("Installed = %+v before Install", got)
	}
	got, err := setup.Install(ctx)
	if err != nil || !got.Installed || got.Program != harnesstest.FakeProgram {
		t.Fatalf("Install = %+v, %v", got, err)
	}
	if got := setup.Installed(ctx); !got.Installed {
		t.Fatalf("Installed = %+v after Install", got)
	}
	if _, err := setup.FinishSignIn(ctx, setupCode); err == nil {
		t.Fatal("a code was taken with no sign-in started")
	}
	start, err := setup.StartSignIn(ctx)
	if err != nil || start.URL != harnesstest.FakeSignInURL || !start.NeedsCode {
		t.Fatalf("StartSignIn = %+v, %v", start, err)
	}
	if _, err := setup.FinishSignIn(ctx, "wrong"); err == nil {
		t.Fatal("a wrong code was taken")
	}
	if c.Auth().SignedIn {
		t.Fatal("signed in by a wrong code")
	}
	chooser, ok := setup.(harness.SignInChooser)
	if !ok {
		t.Fatal("the client offers no choice of sign-in")
	}
	if choices := chooser.SignInChoices(ctx); len(choices) != 2 || choices[1] != (harness.SignInChoice{ID: "b", Label: "Account B"}) {
		t.Fatalf("SignInChoices = %+v", choices)
	}
	if _, err := chooser.StartSignInWith(ctx, "nope"); err == nil {
		t.Fatal("a sign-in not among the choices was started")
	}
	if start, err := chooser.StartSignInWith(ctx, "b"); err != nil || start.URL != harnesstest.FakeSignInURL {
		t.Fatalf("StartSignInWith = %+v, %v", start, err)
	}
	auth, err := setup.FinishSignIn(ctx, setupCode)
	if err != nil || !auth.SignedIn {
		t.Fatalf("FinishSignIn = %+v, %v", auth, err)
	}
	if !c.Auth().SignedIn {
		t.Fatal("Auth says signed out after the sign-in")
	}
	connectors, err := setup.Connectors(ctx)
	if err != nil || len(connectors) != 1 || connectors[0] != "Gmail" {
		t.Fatalf("Connectors = %v, %v", connectors, err)
	}
}

// A harness without Setup still works over the pipe, and the host can
// tell it lacks Setup; asked anyway, it answers with an error.
func TestAHarnessWithoutSetup(t *testing.T) {
	c, err := start(t, "no-setup", harness.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := harness.SetupOf(c); ok {
		t.Fatal("SetupOf took a harness without Setup")
	}
	if missing := c.Capabilities().Missing(harness.Capabilities{Setup: true}); len(missing) != 1 || missing[0] != "setup" {
		t.Fatalf("Missing = %v", missing)
	}
	if _, err := c.Install(context.Background()); err == nil {
		t.Fatal("Install answered by a harness without Setup")
	}
	if choices := c.SignInChoices(context.Background()); len(choices) != 0 {
		t.Fatalf("SignInChoices = %+v from a harness without Setup", choices)
	}
	if result, err := c.Run(context.Background(), harness.Turn{Prompt: "hi"}); err != nil || result.Text != "you said hi" {
		t.Fatalf("Run = %+v, %v", result, err)
	}
}
