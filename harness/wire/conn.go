// Package wire is the harness contract over a pipe: a host starts a
// harness as a program of its own (Start) and holds it as a
// harness.Harness, and a harness program serves any harness.Harness
// (Serve). Neither side imports the other's code: they share only the
// contract, and this protocol.
//
// The protocol is JSON-RPC 2.0, one message a line, both ways over the
// program's standard input and output; its standard error is the host's
// to log. The host calls:
//
//   - init, first, with the protocol version and harness.Options (all but
//     the gate); a version the program does not speak is refused, naming
//     both;
//   - run, a turn, and steer, a message into a running turn; cancel, a
//     notification, ends a running turn;
//   - started, forget, auth, capabilities, protected and probe, as the
//     contract's methods of those names;
//   - naming.call, naming.name and naming.shell, as harness.Naming's.
//   - setup.installed, setup.install, setup.sign_in,
//     setup.finish_sign_in and setup.connectors, as harness.Setup's, of a
//     harness whose capabilities say it has Setup; another answers them
//     with an error.
//
// The harness calls decide, the host's gate on a tool call, and sends
// answer notifications, each answer of a running turn as it comes. A call
// the harness cannot put to the gate, as when the host has gone, is
// refused.
package wire

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
)

// Protocol is the version of this protocol, which init carries: a host
// and a harness speaking different ones refuse each other.
const Protocol = 1

// maxLine is the longest message read.
const maxLine = 64 * 1024 * 1024

// message is one JSON-RPC 2.0 message: a request (Method and ID), a
// notification (Method, no ID) or a response (ID, Result or Error).
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Error is a JSON-RPC error: the other side's answer to a call that
// failed.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// The JSON-RPC error codes used.
const (
	codeNoMethod = -32601
	codeFailed   = -32000
)

// handler answers the other side's requests; notify takes its
// notifications, in the order they come.
type handler struct {
	request func(ctx context.Context, method string, params json.RawMessage) (any, error)
	notify  func(method string, params json.RawMessage)
}

// conn is one side of the pipe.
type conn struct {
	out     io.Writer
	writeMu sync.Mutex

	mu      sync.Mutex
	next    int64
	pending map[int64]chan message
	ended   error
	done    chan struct{}

	handler handler
	// ctx is cancelled as the pipe ends, for the requests in hand.
	ctx    context.Context
	cancel context.CancelFunc
	// handling counts the requests in hand.
	handling sync.WaitGroup
}

func newConn(out io.Writer, h handler) *conn {
	ctx, cancel := context.WithCancel(context.Background())
	return &conn{out: out, pending: map[int64]chan message{}, done: make(chan struct{}), handler: h, ctx: ctx, cancel: cancel}
}

// read reads messages from in until it ends, then fails every call still
// waiting with what end makes of how it ended.
func (c *conn) read(in io.Reader, end func(error) error) {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), maxLine)
	for scanner.Scan() {
		var m message
		if json.Unmarshal(scanner.Bytes(), &m) != nil {
			continue
		}
		switch {
		case m.Method == "" && m.ID != nil:
			c.mu.Lock()
			reply, ok := c.pending[*m.ID]
			delete(c.pending, *m.ID)
			c.mu.Unlock()
			if ok {
				reply <- m
			}
		case m.Method != "" && m.ID != nil:
			c.handling.Add(1)
			go func() {
				defer c.handling.Done()
				c.answer(*m.ID, m.Method, m.Params)
			}()
		case m.Method != "" && c.handler.notify != nil:
			c.handler.notify(m.Method, m.Params)
		}
	}
	err := scanner.Err()
	if err == nil {
		err = io.EOF
	}
	err = end(err)
	c.cancel()
	c.mu.Lock()
	c.ended = err
	for id, reply := range c.pending {
		close(reply)
		delete(c.pending, id)
	}
	close(c.done)
	c.mu.Unlock()
}

// answer runs a request's handler and writes its response.
func (c *conn) answer(id int64, method string, params json.RawMessage) {
	result, err := c.handler.request(c.ctx, method, params)
	response := message{JSONRPC: "2.0", ID: &id}
	if err != nil {
		var rpcErr *Error
		if !errors.As(err, &rpcErr) {
			rpcErr = &Error{Code: codeFailed, Message: err.Error()}
		}
		response.Error = rpcErr
	} else {
		data, marshalErr := json.Marshal(result)
		if marshalErr != nil {
			response.Error = &Error{Code: codeFailed, Message: marshalErr.Error()}
		} else {
			response.Result = data
		}
	}
	_ = c.write(response)
}

func (c *conn) write(m message) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.out.Write(append(data, '\n'))
	return err
}

// err is how the pipe ended; nil while it is open.
func (c *conn) err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ended
}

// start sends a request and returns the channel its response comes on,
// closed if the pipe ends first.
func (c *conn) start(method string, params any) (chan message, int64, error) {
	data, err := json.Marshal(params)
	if err != nil {
		return nil, 0, err
	}
	reply := make(chan message, 1)
	c.mu.Lock()
	if c.ended != nil {
		err := c.ended
		c.mu.Unlock()
		return nil, 0, err
	}
	c.next++
	id := c.next
	c.pending[id] = reply
	c.mu.Unlock()
	if err := c.write(message{JSONRPC: "2.0", ID: &id, Method: method, Params: data}); err != nil {
		c.forget(id)
		if ended := c.err(); ended != nil {
			return nil, 0, ended
		}
		return nil, 0, err
	}
	return reply, id, nil
}

func (c *conn) forget(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// finish reads a response into result.
func (c *conn) finish(m message, ok bool, method string, result any) error {
	if !ok {
		return c.err()
	}
	if m.Error != nil {
		return m.Error
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(m.Result, result); err != nil {
		return fmt.Errorf("%s: reading the answer: %w", method, err)
	}
	return nil
}

// call sends a request and waits for its response, read into result,
// until ctx ends.
func (c *conn) call(ctx context.Context, method string, params any, result any) error {
	reply, id, err := c.start(method, params)
	if err != nil {
		return err
	}
	select {
	case m, ok := <-reply:
		return c.finish(m, ok, method, result)
	case <-ctx.Done():
		c.forget(id)
		return ctx.Err()
	}
}

// notify sends a notification.
func (c *conn) notify(method string, params any) error {
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.write(message{JSONRPC: "2.0", Method: method, Params: data})
}

// noMethod is the error for a method this side does not have.
func noMethod(method string) error {
	return &Error{Code: codeNoMethod, Message: "no method " + strconv.Quote(method)}
}

// decode reads params into v.
func decode(method string, params json.RawMessage, v any) error {
	if err := json.Unmarshal(params, v); err != nil {
		return fmt.Errorf("%s: reading the params: %w", method, err)
	}
	return nil
}
