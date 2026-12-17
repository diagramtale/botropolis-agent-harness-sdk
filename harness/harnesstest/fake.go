package harnesstest

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// Fake is a harness for tests: each turn is answered by Answer, its tool
// calls put through Gate in process. Its zero value answers every turn
// "ok", is signed in, and has every capability.
type Fake struct {
	// Answer answers a turn; nil answers "ok". Tools are the turn's agent:
	// each tool call it makes goes through Gate.
	Answer func(ctx context.Context, turn harness.Turn, tools *Agent) (harness.Result, error)
	// Gate is the gate every tool call goes through; with none, every
	// call is refused, as an unreachable gate's would be.
	Gate harness.Gate
	// Names is the harness's naming; Naming{HostServer: "host"} when nil.
	Names harness.Naming
	// SignedOut makes Auth say no turn can run, with SignInLine.
	SignedOut  bool
	SignInLine string
	// Lacks are the capabilities it does not have.
	Lacks harness.Capabilities
	// Guarded are its Protected.
	Guarded harness.Protected
	// Its Setup: its agent is installed unless NotInstalled, and Install
	// installs it, or fails with InstallErr. FinishSignIn takes
	// SignInCode, and signs the fake in; any other code is refused.
	// ConnectorNames are its Connectors.
	NotInstalled   bool
	InstallErr     error
	SignInCode     string
	ConnectorNames []string
	// Choices are its SignInChoices; StartSignInWith takes one of them,
	// and Chosen says which it was given last.
	Choices []harness.SignInChoice
	chosen  string

	mu       sync.Mutex
	turns    []harness.Turn
	started  bool
	installs int
	signIn   bool
}

var (
	_ harness.Harness       = (*Fake)(nil)
	_ harness.Setup         = (*Fake)(nil)
	_ harness.SignInChooser = (*Fake)(nil)
)

// Agent is a fake turn's agent, making tool calls through the gate.
type Agent struct {
	fake *Fake
	turn harness.Turn
	// Calls are the calls it made, each with what it was told.
	Calls []harness.Call
}

// Call makes a tool call, named and given input as the agent would: the
// gate decides it, and the call "runs", its output Output when allowed,
// the gate's reason when not.
func (a *Agent) Call(ctx context.Context, name string, input []byte, output string) harness.Decision {
	call := a.fake.Naming().Call(name, input, "")
	decision := a.fake.decide(ctx, call)
	result := harness.Call{Tool: name, Input: input, Output: output}
	if !decision.Allowed {
		result.Output, result.IsError = decision.Reason, true
	}
	a.Calls = append(a.Calls, result)
	return decision
}

// Shell makes a shell call of command, as the agent would: the gate
// decides it, and the command it allows, or the one it gives to run
// instead, runs with sh, its output the call's.
func (a *Agent) Shell(ctx context.Context, command string) harness.Decision {
	name, input := a.fake.Naming().Shell(command)
	call := a.fake.Naming().Call(name, input, "")
	decision := a.fake.decide(ctx, call)
	result := harness.Call{Tool: name, Input: input}
	switch {
	case !decision.Allowed:
		result.Output, result.IsError = decision.Reason, true
	default:
		run := command
		if decision.Command != "" {
			run = decision.Command
		}
		out, err := exec.CommandContext(ctx, "sh", "-c", run).CombinedOutput()
		result.Output, result.IsError = string(out), err != nil
	}
	a.Calls = append(a.Calls, result)
	return decision
}

// RunPrefix starts a prompt the stand-in agent reads as a shell command
// to run (StandIn, Conformance).
const RunPrefix = "run: "

// StandIn is the stand-in agent Conformance asks a harness's Factory for,
// as a Fake's Answer: a prompt "run: <command>" makes one shell call of
// the command; every turn answers with the prompt's text.
func StandIn(ctx context.Context, turn harness.Turn, agent *Agent) (harness.Result, error) {
	if command, ok := strings.CutPrefix(turn.Prompt, RunPrefix); ok {
		agent.Shell(ctx, command)
	}
	return harness.Result{Text: "you said " + turn.Prompt}, nil
}

func (f *Fake) decide(ctx context.Context, call harness.ToolCall) harness.Decision {
	if f.Gate == nil {
		return harness.Decision{Reason: "the gate could not be reached"}
	}
	return f.Gate.Decide(ctx, call)
}

// Run answers the turn, taking its steered messages in as it runs: an
// answer with Answered empty answers every one of them.
func (f *Fake) Run(ctx context.Context, turn harness.Turn) (harness.Result, error) {
	f.mu.Lock()
	f.turns = append(f.turns, turn)
	f.mu.Unlock()
	steering := turn.Steering
	if steering == nil {
		steering = &harness.Steering{}
	}
	if f.Lacks.Steering {
		// It takes no message in; the prompt alone is the turn's.
		steering = &harness.Steering{}
	}
	_ = steering.Attach(func(string, string) error { return nil }, turn.Prompt)
	agent := &Agent{fake: f, turn: turn}
	var result harness.Result
	var err error
	if f.Answer != nil {
		result, err = f.Answer(ctx, turn, agent)
	} else {
		result = harness.Result{Text: "ok", Answers: []harness.Answer{{Text: "ok"}}}
	}
	steering.Detach()
	if err != nil {
		return harness.Result{}, err
	}
	if len(result.Answers) == 0 {
		result.Answers = []harness.Answer{{Text: result.Text, IsError: result.IsError}}
	}
	for i := range result.Answers {
		if result.Answers[i].Answered == nil {
			result.Answers[i].Answered = steering.Written()
		}
	}
	result.Calls = append(agent.Calls, result.Calls...)
	if !turn.Fresh {
		f.mu.Lock()
		f.started = true
		f.mu.Unlock()
	}
	return result, nil
}

// Turns are the turns it was given, in order.
func (f *Fake) Turns() []harness.Turn {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]harness.Turn(nil), f.turns...)
}

// Started reports whether a turn not fresh ran since the last Forget.
func (f *Fake) Started() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started
}

// Forget ends the conversation.
func (f *Fake) Forget() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = false
	return nil
}

// Auth is signed in unless SignedOut.
func (f *Fake) Auth() harness.Auth {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SignedOut {
		return harness.Auth{SignIn: f.SignInLine}
	}
	return harness.Auth{SignedIn: true, Who: "the fake"}
}

// Capabilities are all but Lacks.
func (f *Fake) Capabilities() harness.Capabilities {
	return harness.Capabilities{Steering: !f.Lacks.Steering, Connectors: !f.Lacks.Connectors, Agents: !f.Lacks.Agents, Effort: !f.Lacks.Effort, Setup: !f.Lacks.Setup}
}

// FakeProgram is the program its Installed names.
const FakeProgram = "Fake agent 1.0"

// Installed is installed unless NotInstalled.
func (f *Fake) Installed(context.Context) harness.Install {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.NotInstalled {
		return harness.Install{}
	}
	return harness.Install{Installed: true, Program: FakeProgram}
}

// Install installs it, unless InstallErr.
func (f *Fake) Install(ctx context.Context) (harness.Install, error) {
	f.mu.Lock()
	f.installs++
	if f.InstallErr == nil {
		f.NotInstalled = false
	}
	err := f.InstallErr
	f.mu.Unlock()
	if err != nil {
		return harness.Install{}, err
	}
	return f.Installed(ctx), nil
}

// Installs is how many times Install was called.
func (f *Fake) Installs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.installs
}

// FakeSignInURL is the page its sign-in opens.
const FakeSignInURL = "https://example.com/sign-in"

// StartSignIn starts a sign-in taking a code.
func (f *Fake) StartSignIn(context.Context) (harness.SignInStart, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signIn = true
	return harness.SignInStart{URL: FakeSignInURL, NeedsCode: true}, nil
}

// FinishSignIn signs it in when code is SignInCode, ending the sign-in
// either way.
func (f *Fake) FinishSignIn(_ context.Context, code string) (harness.Auth, error) {
	f.mu.Lock()
	started := f.signIn
	f.signIn = false
	if started && code == f.SignInCode {
		f.SignedOut = false
	}
	f.mu.Unlock()
	switch {
	case !started:
		return harness.Auth{}, errors.New("no sign-in is waiting for a code")
	case code != f.SignInCode:
		return harness.Auth{}, errors.New("the code was refused")
	}
	return f.Auth(), nil
}

// SignInChoices are Choices.
func (f *Fake) SignInChoices(context.Context) []harness.SignInChoice {
	return append([]harness.SignInChoice(nil), f.Choices...)
}

// StartSignInWith starts a sign-in as StartSignIn does, for one of
// Choices.
func (f *Fake) StartSignInWith(ctx context.Context, choice string) (harness.SignInStart, error) {
	for _, c := range f.Choices {
		if c.ID == choice {
			f.mu.Lock()
			f.chosen = choice
			f.mu.Unlock()
			return f.StartSignIn(ctx)
		}
	}
	return harness.SignInStart{}, fmt.Errorf("no sign-in %q", choice)
}

// Chosen is the choice StartSignInWith was given last.
func (f *Fake) Chosen() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.chosen
}

// Connectors are ConnectorNames.
func (f *Fake) Connectors(context.Context) ([]string, error) {
	return append([]string(nil), f.ConnectorNames...), nil
}

// Naming is Names, or Naming{HostServer: "host"}.
func (f *Fake) Naming() harness.Naming {
	if f.Names != nil {
		return f.Names
	}
	return Naming{HostServer: "host"}
}

// Protected are Guarded.
func (f *Fake) Protected() harness.Protected { return f.Guarded }

// Probe puts call through Gate; with none, the gate can't be reached.
func (f *Fake) Probe(ctx context.Context, call harness.ToolCall) (harness.Decision, error) {
	if f.Gate == nil {
		return harness.Decision{}, errors.New("the gate could not be reached")
	}
	return f.Gate.Decide(ctx, call), nil
}

// GateFunc is a function as a harness.Gate.
type GateFunc func(ctx context.Context, call harness.ToolCall) harness.Decision

// Decide calls f.
func (f GateFunc) Decide(ctx context.Context, call harness.ToolCall) harness.Decision {
	return f(ctx, call)
}
