package wire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// Factory makes the harness a program serves, from the options the host
// gave in init. Their Gate reaches the host's over the pipe.
type Factory func(ctx context.Context, options harness.Options) (harness.Harness, error)

// Serve serves the harness factory makes over in and out, a program's
// standard input and output, until in ends or ctx does: then every
// running turn is cancelled, and the harness closed if it is an
// io.Closer. A tool call put to the gate once the host has gone is
// refused.
func Serve(ctx context.Context, in io.Reader, out io.Writer, factory Factory) error {
	s := &server{factory: factory, running: map[string]*running{}, cancelled: map[string]bool{}}
	s.conn = newConn(out, handler{request: s.handle, notify: s.notified})
	read := make(chan struct{})
	go func() {
		s.conn.read(in, func(err error) error {
			if errors.Is(err, io.EOF) {
				return errors.New("the host closed the pipe")
			}
			return fmt.Errorf("reading from the host: %w", err)
		})
		close(read)
	}()
	select {
	case <-read:
	case <-ctx.Done():
	}
	s.mu.Lock()
	for _, turn := range s.running {
		turn.cancel()
	}
	h := s.harness
	s.mu.Unlock()
	s.conn.cancel()
	if closer, ok := h.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

// server is a harness program's side of the pipe.
type server struct {
	conn    *conn
	factory Factory

	mu      sync.Mutex
	harness harness.Harness
	running map[string]*running
	// cancelled are turns a cancel came for before their run was in
	// hand: the run, once it is, starts cancelled.
	cancelled map[string]bool
}

// running is a turn in hand: its cancel, and its steering when it
// takes messages.
type running struct {
	cancel   context.CancelFunc
	steering *harness.Steering
}

// gate is the host's gate, over the pipe.
type gate struct{ conn *conn }

func (g gate) Decide(ctx context.Context, call harness.ToolCall) harness.Decision {
	var decision harness.Decision
	if err := g.conn.call(ctx, methodDecide, call, &decision); err != nil {
		return harness.Decision{Reason: "the gate could not be reached: " + err.Error()}
	}
	return decision
}

func (s *server) notified(method string, params json.RawMessage) {
	if method != methodCancel {
		return
	}
	var ref turnRef
	if json.Unmarshal(params, &ref) != nil {
		return
	}
	s.mu.Lock()
	turn := s.running[ref.Turn]
	if turn == nil {
		// Its run may not be in hand yet: requests are handled apart
		// from the notifications read before them.
		s.cancelled[ref.Turn] = true
	}
	s.mu.Unlock()
	if turn != nil {
		turn.cancel()
	}
}

func (s *server) handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method == methodInit {
		return s.init(ctx, params)
	}
	s.mu.Lock()
	h := s.harness
	s.mu.Unlock()
	if h == nil {
		return nil, errors.New(method + ": init first")
	}
	switch method {
	case methodRun:
		return s.run(ctx, h, params)
	case methodSteer:
		var steer steerParams
		if err := decode(method, params, &steer); err != nil {
			return nil, err
		}
		s.mu.Lock()
		turn := s.running[steer.Turn]
		s.mu.Unlock()
		return turn != nil && turn.steering != nil && turn.steering.Offer(steer.ID, steer.Text), nil
	case methodStarted:
		return h.Started(), nil
	case methodForget:
		return nil, h.Forget()
	case methodAuth:
		return h.Auth(), nil
	case methodCapabilities:
		return h.Capabilities(), nil
	case methodProtected:
		return h.Protected(), nil
	case methodProbe:
		var probe probeParams
		if err := decode(method, params, &probe); err != nil {
			return nil, err
		}
		return h.Probe(ctx, probe.Call)
	case methodSetupInstalled, methodSetupInstall, methodSetupSignIn, methodSetupFinish, methodSetupConnectors, methodSetupChoices:
		return s.setup(ctx, h, method, params)
	case methodNamingCall:
		var call namingCallParams
		if err := decode(method, params, &call); err != nil {
			return nil, err
		}
		return h.Naming().Call(call.Name, call.Input, call.Cwd), nil
	case methodNamingName:
		var name namingNameParams
		if err := decode(method, params, &name); err != nil {
			return nil, err
		}
		return h.Naming().Name(name.Server, name.Action), nil
	case methodNamingShell:
		var shell namingShellParams
		if err := decode(method, params, &shell); err != nil {
			return nil, err
		}
		name, input := h.Naming().Shell(shell.Command)
		return shellResult{Name: name, Input: input}, nil
	}
	return nil, noMethod(method)
}

func (s *server) init(ctx context.Context, params json.RawMessage) (any, error) {
	var init initParams
	if err := decode(methodInit, params, &init); err != nil {
		return nil, err
	}
	if init.Protocol != Protocol {
		return nil, fmt.Errorf("the host speaks harness wire protocol %d, this harness %d", init.Protocol, Protocol)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.harness != nil {
		return nil, errors.New("init: already made")
	}
	init.Options.Gate = gate{s.conn}
	h, err := s.factory(ctx, init.Options)
	if err != nil {
		return nil, err
	}
	s.harness = h
	return initResult{Protocol: Protocol}, nil
}

func (s *server) run(ctx context.Context, h harness.Harness, params json.RawMessage) (any, error) {
	var p turnParams
	if err := decode(methodRun, params, &p); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	turn := p.turn()
	in := &running{cancel: cancel}
	if p.Steering {
		in.steering = &harness.Steering{}
		turn.Steering = in.steering
	}
	if p.Answers {
		turn.OnAnswer = func(answer harness.Answer) {
			_ = s.conn.notify(methodAnswer, answerParams{Turn: p.ID, Answer: answer})
		}
	}
	s.mu.Lock()
	if _, taken := s.running[p.ID]; taken {
		s.mu.Unlock()
		return nil, fmt.Errorf("run: a turn %s is already running", p.ID)
	}
	s.running[p.ID] = in
	if s.cancelled[p.ID] {
		delete(s.cancelled, p.ID)
		cancel()
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.running, p.ID)
		s.mu.Unlock()
	}()
	return h.Run(ctx, turn)
}

// setup answers Setup's requests, when the harness has it.
func (s *server) setup(ctx context.Context, h harness.Harness, method string, params json.RawMessage) (any, error) {
	setup, ok := h.(harness.Setup)
	if !ok {
		return nil, noMethod(method)
	}
	switch method {
	case methodSetupInstalled:
		return setup.Installed(ctx), nil
	case methodSetupInstall:
		return setup.Install(ctx)
	case methodSetupSignIn:
		var signIn signInParams
		if len(params) > 0 && string(params) != "null" {
			if err := decode(method, params, &signIn); err != nil {
				return nil, err
			}
		}
		if signIn.Choice == "" {
			return setup.StartSignIn(ctx)
		}
		chooser, ok := setup.(harness.SignInChooser)
		if !ok {
			return nil, fmt.Errorf("this harness offers no choice of sign-in: %q", signIn.Choice)
		}
		return chooser.StartSignInWith(ctx, signIn.Choice)
	case methodSetupChoices:
		choices := []harness.SignInChoice{}
		if chooser, ok := setup.(harness.SignInChooser); ok {
			choices = append(choices, chooser.SignInChoices(ctx)...)
		}
		return choices, nil
	case methodSetupFinish:
		var finish finishParams
		if err := decode(method, params, &finish); err != nil {
			return nil, err
		}
		return setup.FinishSignIn(ctx, finish.Code)
	}
	connectors, err := setup.Connectors(ctx)
	if connectors == nil {
		connectors = []string{}
	}
	return connectors, err
}
