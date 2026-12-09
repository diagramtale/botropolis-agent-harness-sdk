package harness

import (
	"context"
	"encoding/json"
)

// Kind is what a tool does, whatever the agent calls it: the host's gate
// judges the kind, never a harness's own tool names.
type Kind string

const (
	// Shell runs a shell command (ToolCall.Command).
	Shell Kind = "shell"
	// Read reads the files it names (ToolCall.Paths), and changes nothing.
	Read Kind = "read"
	// Search reads every file under the folders it names
	// (ToolCall.Paths), or its pattern's (ToolCall.Pattern).
	Search Kind = "search"
	// Write writes the files it names, whole.
	Write Kind = "write"
	// Edit changes the files it names in place.
	Edit Kind = "edit"
	// Fetch reads the web.
	Fetch Kind = "fetch"
	// Delegate hands work to a subagent.
	Delegate Kind = "delegate"
	// Schema only loads other tools' schemas into the turn, and does
	// nothing else.
	Schema Kind = "schema"
	// Host is a tool of the host's own MCP server (Options.HostTools).
	Host Kind = "host"
	// Connector is a tool of any other MCP server the agent has, such as
	// the person's Gmail.
	Connector Kind = "connector"
	// Other is any other tool: a policy that knows it may allow it by name.
	Other Kind = "other"
)

// ReadOnly is whether a tool of kind k only reads the paths it names.
func (k Kind) ReadOnly() bool { return k == Read || k == Search }

// ToolCall is one tool call the agent is about to make, as the gate judges
// it: what the harness made of the agent's own call (Naming.Call), and
// what the host knows of the turn.
type ToolCall struct {
	// Name is the tool's name as the agent calls it, such as "Bash": what
	// an approval is bound to.
	Name string `json:"name"`
	// Kind is what the tool does.
	Kind Kind `json:"kind"`
	// Server and Action are, for a Host or Connector tool, its MCP server's
	// name and the tool's name on that server, such as "send".
	Server string `json:"server,omitempty"`
	Action string `json:"action,omitempty"`
	// Title is a Connector's name in words, as a card shows it, such as
	// "Gmail" or "Google Calendar".
	Title string `json:"title,omitempty"`
	// Input is the call's input, as the agent gave it.
	Input json.RawMessage `json:"input,omitempty"`
	// Command is a Shell call's command line.
	Command string `json:"command,omitempty"`
	// Paths are the files and folders the call names, as it names them:
	// relative ones are in Cwd. Any kind of call may name some.
	Paths []string `json:"paths,omitempty"`
	// Content is, for a Write or Edit call, what the file at Paths[0]
	// would hold once the call ran, as the harness works it out from the
	// agent's input: a write's content, or the file as it is now with the
	// edit applied. It is nil when the harness cannot say, as for an
	// input it cannot read: a gate checking what is written refuses the
	// call then.
	Content *string `json:"content,omitempty"`
	// Pattern is a Search call's glob, under Paths[0] when it names a
	// folder, else Cwd.
	Pattern string `json:"pattern,omitempty"`
	// Cwd is the folder the call runs in; the work folder when empty.
	Cwd string `json:"cwd,omitempty"`
	// Conversation is the turn's chat, and Held the approval whose held
	// run makes the call: both from the turn's environment (Turn.Env,
	// ConversationEnv and HeldEnv), never from the agent, which can't set
	// them.
	Conversation string `json:"conversation,omitempty"`
	Held         string `json:"held,omitempty"`
}

// The variables of a turn's environment (Turn.Env) the gate reads a call's
// Conversation and Held from.
const (
	ConversationEnv = "HOST_CONVERSATION"
	HeldEnv         = "HOST_HELD"
)

// Decision is the gate's answer on a tool call.
type Decision struct {
	// Allowed is whether the call may run.
	Allowed bool `json:"allowed"`
	// Reason, when it may not, says why and what to do instead: the
	// harness gives it to the agent as the call's result.
	Reason string `json:"reason,omitempty"`
	// Command, when set on an allowed Shell call, is the command to run
	// instead of the agent's: its own, under the host's sandbox. A harness
	// that cannot run it instead must refuse the call.
	Command string `json:"command,omitempty"`
}

// Gate decides on each tool call before it runs. Every call an agent
// makes goes through it, and a call it cannot reach is refused.
type Gate interface {
	Decide(ctx context.Context, call ToolCall) Decision
}

// Naming is how a harness names tools to its agent, and so how the
// host reads the names an agent gives it (an approval asked for by
// name, a turn's tools).
type Naming interface {
	// Call is the gate's view of a call to the tool the agent names name,
	// with input, in cwd: its kind, and the command, paths and pattern
	// its input holds.
	Call(name string, input json.RawMessage, cwd string) ToolCall
	// Name is the name the agent knows the tool action of the MCP server
	// server by.
	Name(server string, action string) string
	// Shell is the name and input of a call running command in a shell:
	// the host probes the gate with one.
	Shell(command string) (name string, input json.RawMessage)
}
