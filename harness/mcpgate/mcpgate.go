// Package mcpgate gates an agent whose tools are all MCP servers: a
// harness turns its agent's own tools off and gives it each of the host's
// MCP servers through a proxy (Proxy), and a shell of its own (Shell)
// besides. Every tools/call a proxy reads is put to the harness's gate
// before it goes on: the proxy asks the harness over a Unix socket
// (Listen, Ask), which checks the gate and answers with the decision. A
// refused call never reaches its server; its reason is the call's result.
//
// The socket is in a fresh private folder, named with the harness's
// process ID in the proxy's environment (SocketEnv, PIDEnv): a proxy
// believes only the process that started the agent, so a server a tool
// call put in its place is not believed, and a gate it cannot reach
// refuses the call.
package mcpgate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// The variables of a proxy's environment that say where the gate is, and
// the folder a shell command runs in when the call names none.
const (
	SocketEnv = "MCPGATE_SOCKET"
	PIDEnv    = "MCPGATE_PID"
	CwdEnv    = "MCPGATE_CWD"
)

// askTimeout bounds one call's wait for the gate: a person may be asked.
const askTimeout = 10 * time.Minute

// Request is one tool call a proxy puts to the gate: its MCP server's name
// and the tool's (Action), its input, and the turn's conversation and held
// approval from the proxy's environment (harness.ConversationEnv,
// harness.HeldEnv), which the agent cannot set.
type Request struct {
	Server       string          `json:"server"`
	Action       string          `json:"action"`
	Input        json.RawMessage `json:"input,omitempty"`
	Cwd          string          `json:"cwd,omitempty"`
	Conversation string          `json:"conversation,omitempty"`
	Held         string          `json:"held,omitempty"`
}

// Decide is the harness's side: the gate's decision on a request. It
// names the call as its agent knows it and asks harness.Options.Gate.
type Decide func(ctx context.Context, request Request) harness.Decision

// Server answers proxies' requests with decide.
type Server struct {
	listener net.Listener
	dir      string
	socket   string
}

// Listen starts answering proxies on a socket of its own.
func Listen(decide Decide) (*Server, error) {
	if decide == nil {
		return nil, errors.New("mcpgate: no gate")
	}
	dir, err := os.MkdirTemp("", "mg")
	if err != nil {
		return nil, err
	}
	socket := filepath.Join(dir, "gate.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("mcpgate: listening: %w", err)
	}
	s := &Server{listener: listener, dir: dir, socket: socket}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var request Request
				if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&request); err != nil {
					return
				}
				ctx, cancel := context.WithTimeout(context.Background(), askTimeout)
				defer cancel()
				_ = json.NewEncoder(conn).Encode(decide(ctx, request))
			}()
		}
	}()
	return s, nil
}

// Env is what a proxy needs in its environment to reach this server.
func (s *Server) Env() []string {
	return []string{SocketEnv + "=" + s.socket, PIDEnv + "=" + strconv.Itoa(os.Getpid())}
}

// Close stops answering: a proxy still asking is refused.
func (s *Server) Close() error {
	err := s.listener.Close()
	_ = os.RemoveAll(s.dir)
	return err
}

// Ask puts request to the gate its environment names, and returns the
// decision. An error is a gate that could not be reached or believed,
// which refuses the call.
func Ask(ctx context.Context, request Request) (harness.Decision, error) {
	return AskWith(ctx, os.Getenv, request)
}

// AskWith is Ask, reading the gate's address, and the turn's conversation
// and held approval, with getenv rather than from this process's
// environment: a harness probing its own gate gives its proxies' (Server.Env).
func AskWith(ctx context.Context, getenv func(string) string, request Request) (harness.Decision, error) {
	socket := getenv(SocketEnv)
	pid, err := strconv.Atoi(getenv(PIDEnv))
	if socket == "" || err != nil {
		return harness.Decision{}, errors.New("the gate is not reachable: this server runs only under its harness")
	}
	if request.Conversation == "" {
		request.Conversation = getenv(harness.ConversationEnv)
	}
	if request.Held == "" {
		request.Held = getenv(harness.HeldEnv)
	}
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return harness.Decision{}, fmt.Errorf("the gate is not reachable: %w", err)
	}
	defer conn.Close()
	peer, err := peerPID(conn.(*net.UnixConn))
	if err != nil {
		return harness.Decision{}, fmt.Errorf("the gate's socket can't be checked: %w", err)
	}
	if peer != pid {
		return harness.Decision{}, fmt.Errorf("the gate's socket is held by process %d, not the harness (%d)", peer, pid)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return harness.Decision{}, fmt.Errorf("asking the gate: %w", err)
	}
	var decision harness.Decision
	if err := json.NewDecoder(conn).Decode(&decision); err != nil {
		return harness.Decision{}, fmt.Errorf("reading the gate's answer: %w", err)
	}
	return decision, nil
}
