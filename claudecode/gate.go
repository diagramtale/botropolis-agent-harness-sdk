package claudecode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// How the hook (RunHook), which Claude Code starts before each tool call,
// reaches the gate the harness was given (harness.Options.Gate): the
// harness listens on a Unix socket in a fresh private folder and gives
// its path, and its own process ID, to Claude Code's environment, which
// the hook inherits. The hook checks that the process at the other end of
// the socket is that harness, so a server a tool call put there is not
// believed; a gate it cannot reach blocks the call.
const (
	GateSocketEnv = "CLAUDE_HARNESS_GATE"
	GatePIDEnv    = "CLAUDE_HARNESS_PID"
)

// allowMark is the server's answer for a call allowed as it is, for
// which the hook prints nothing: an empty answer is a failure.
const allowMark = "allow\n"

// hookTimeout bounds one call's wait for the gate.
const hookTimeout = 10 * time.Minute

// hookRequest is what the hook sends the harness: Claude Code's
// PreToolUse input, and the turn's conversation and held approval from
// the hook's environment (harness.ConversationEnv, harness.HeldEnv), which
// the agent can't set.
type hookRequest struct {
	Input        json.RawMessage `json:"input"`
	Conversation string          `json:"conversation,omitempty"`
	Held         string          `json:"held,omitempty"`
}

// gateServer serves the gate to the hook.
type gateServer struct {
	listener net.Listener
	dir      string
	socket   string
}

// listenGate starts serving gate to the hook, its calls read by naming;
// with no gate, every call is refused.
func listenGate(naming Naming, gate harness.Gate) (*gateServer, error) {
	dir, err := os.MkdirTemp("", "ch")
	if err != nil {
		return nil, err
	}
	socket := filepath.Join(dir, "gate.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("claudecode: listening for the hook: %w", err)
	}
	s := &gateServer{listener: listener, dir: dir, socket: socket}
	hook := Hook(naming)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var request hookRequest
				if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&request); err != nil {
					return
				}
				decide := func(ctx context.Context, call harness.ToolCall) (harness.Decision, error) {
					if gate == nil {
						return harness.Decision{Reason: "the gate could not be reached"}, nil
					}
					call.Conversation, call.Held = request.Conversation, request.Held
					return gate.Decide(ctx, call), nil
				}
				ctx, cancel := context.WithTimeout(context.Background(), hookTimeout)
				defer cancel()
				var printed bytes.Buffer
				if err := hook(ctx, bytes.NewReader(request.Input), &printed, decide); err != nil {
					// No answer: the hook blocks the call.
					return
				}
				if printed.Len() == 0 {
					printed.WriteString(allowMark)
				}
				_, _ = conn.Write(printed.Bytes())
			}()
		}
	}()
	return s, nil
}

// env is what the hook needs in its environment to reach this server.
func (s *gateServer) env() []string {
	return []string{GateSocketEnv + "=" + s.socket, GatePIDEnv + "=" + strconv.Itoa(os.Getpid())}
}

func (s *gateServer) close() error {
	err := s.listener.Close()
	_ = os.RemoveAll(s.dir)
	return err
}

// RunHook is the hook, as the program Claude Code runs before each tool
// call: Claude Code's PreToolUse input on in goes to the harness that
// started it, over the socket its environment names, and the decision it
// prints goes to out. An error, such as a gate it can't reach, must block
// the call: the program exits with status 2, which Claude Code takes as a
// block, its message on standard error.
func RunHook(ctx context.Context, in io.Reader, out io.Writer) error {
	socket := os.Getenv(GateSocketEnv)
	pid, err := strconv.Atoi(os.Getenv(GatePIDEnv))
	if socket == "" || err != nil {
		return errors.New("the gate is not reachable: this hook runs only under claude-harness")
	}
	input, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	if !json.Valid(input) {
		// What the gate cannot read it refuses: let it say so.
		input, _ = json.Marshal(string(input))
	}
	ctx, cancel := context.WithTimeout(ctx, hookTimeout)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return fmt.Errorf("the gate is not reachable: %w", err)
	}
	defer conn.Close()
	peer, err := peerPID(conn.(*net.UnixConn))
	if err != nil {
		return fmt.Errorf("the gate's socket can't be checked: %w", err)
	}
	if peer != pid {
		return fmt.Errorf("the gate's socket is held by process %d, not the harness (%d)", peer, pid)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	request := hookRequest{Input: input, Conversation: os.Getenv(harness.ConversationEnv), Held: os.Getenv(harness.HeldEnv)}
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return fmt.Errorf("asking the gate: %w", err)
	}
	printed, err := io.ReadAll(conn)
	if err != nil {
		return fmt.Errorf("reading the gate's answer: %w", err)
	}
	if len(printed) == 0 {
		// An allowed call prints nothing: but so does a harness that
		// closed without answering, so listenGate answers an allowed call
		// with allowMark, and nothing at all is a failure.
		return errors.New("the gate gave no answer")
	}
	if string(printed) == allowMark {
		return nil
	}
	_, err = out.Write(printed)
	return err
}
