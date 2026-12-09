// Package harness is the agent harness contract: what the Botropolis bot
// runtime needs of the agent that thinks for a bot, and
// nothing of how any one agent does it. Claude Code is one implementation
// (package claudecode); another agent brings its own.
//
// A harness runs a bot's turns (Harness.Run), names its tools in a way the
// runtime can judge (Naming), and puts every tool call through the bot's
// gate before it runs (Gate). It imports only the standard library.
package harness

import (
	"context"
	"encoding/json"
	"io"
)

// Harness runs an agent's turns for one bot, in one work folder.
type Harness interface {
	// Run runs one turn to its end and returns its answers: in the bot's
	// ongoing conversation, or, when turn.Fresh, in a session of its own
	// that it keeps none of. An error means the turn gave no answer.
	Run(ctx context.Context, turn Turn) (Result, error)
	// Started reports whether the bot has an ongoing conversation, which
	// its next turn continues.
	Started() bool
	// Forget ends the bot's ongoing conversation: its next turn starts a
	// new one.
	Forget() error
	// Auth says whether a turn can run now, and how the person signs the
	// agent in when it cannot.
	Auth() Auth
	// Capabilities says what this harness can do besides running turns.
	Capabilities() Capabilities
	// Naming is how this harness names its tools.
	Naming() Naming
	// Protected are the harness's own files and variables, which no tool
	// call may read or change: the runtime adds them to the bot's gate and
	// sandbox.
	Protected() Protected
	// Probe puts one tool call through the harness's real path to the
	// gate, as a call the agent makes would go, and returns the decision
	// that came back: the runtime's canary checks, before any turn, that
	// the gate is in force. An error means the gate could not be reached,
	// which is as good as a refusal.
	Probe(ctx context.Context, call ToolCall) (Decision, error)
}

// Turn is one turn's input.
type Turn struct {
	// Prompt is what the agent is asked.
	Prompt string
	// Model is the model to use; empty for the harness's default.
	Model string
	// Effort is the model's reasoning effort (low, medium, high, xhigh,
	// max); empty for the default. A harness without Capabilities.Effort
	// ignores it.
	Effort string
	// Env is added to this turn's environment, after the harness's own:
	// its tool calls' and so its gate's.
	Env []string
	// Status says what the turn does, on the bot's card while it runs.
	Status string
	// Fresh runs the turn in a session of its own, not the bot's
	// conversation, and keeps none.
	Fresh bool
	// Label names the turn in the log, as "wake" or "chat".
	Label string
	// Quiet is a turn nobody asked for: it posts to the chat only an answer
	// marked urgent, and its errors only go to the log.
	Quiet bool
	// Mute is a quiet turn that posts nothing at all, urgent or not: its
	// text only goes to the log.
	Mute bool
	// Steering, when set, takes messages into the turn while it runs.
	Steering *Steering
	// OnAnswer, when set, is given each answer as the agent gives it, while
	// the turn may still run.
	OnAnswer func(Answer)
	// SystemPrompt, when set, replaces the agent's system prompt, and the
	// harness's Instructions and Agents are left out: a small turn pays for
	// none of them.
	SystemPrompt string
	// Disallowed are tools, by the names the agent knows them by (Naming),
	// taken out of the turn altogether.
	Disallowed []string
}

// Result is what a turn answered: its last answer's text, every answer,
// and what they cost.
type Result struct {
	Text      string
	IsError   bool
	SessionID string
	Usage     Usage
	Answers   []Answer
	// Tools are the tools the agent had as the turn began, by the names it
	// knows them by (Naming).
	Tools []string
	// Calls are the turn's tool calls with their results.
	Calls []Call
}

// Answered reports whether one of the turn's answers answered the message
// taken in as id (Steering.Offer, or PromptID for the turn's prompt).
func (r Result) Answered(id string) bool {
	for _, answer := range r.Answers {
		for _, answered := range answer.Answered {
			if answered == id {
				return true
			}
		}
	}
	return false
}

// Answer is one answer of a turn: its text, and the messages it answered,
// by the IDs they were taken in with.
type Answer struct {
	Text     string
	IsError  bool
	Answered []string
}

// Call is one tool call of a turn and its result. Tool is the name the
// agent called it by (Naming).
type Call struct {
	Tool    string
	Input   json.RawMessage
	Output  string
	IsError bool
}

// Usage is what a turn cost, in tokens.
type Usage struct {
	InputTokens              int `json:"input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	OutputTokens             int `json:"output_tokens"`
}

// Tokens is every token of the turn, cached ones included.
func (u Usage) Tokens() int {
	return u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens + u.OutputTokens
}

// Add adds other to u.
func (u *Usage) Add(other Usage) {
	u.InputTokens += other.InputTokens
	u.CacheCreationInputTokens += other.CacheCreationInputTokens
	u.CacheReadInputTokens += other.CacheReadInputTokens
	u.OutputTokens += other.OutputTokens
}

// Auth is whether a turn can run now.
type Auth struct {
	// SignedIn is whether a turn can run.
	SignedIn bool
	// Who says what it is signed in as, for the bot's status, such as
	// "this Mac's sign-in" or an account's email; empty when signed out.
	Who string
	// SignIn, when signed out, is the one line telling the person how to
	// sign the agent in.
	SignIn string
}

// Capabilities are what a harness can do besides running turns. A bot
// names those it needs, and the runtime refuses to
// start it on a harness without them.
type Capabilities struct {
	// Steering is taking messages into a running turn (Turn.Steering).
	// Without it, Steering.Offer is always false and the runtime runs each
	// message as a turn of its own.
	Steering bool
	// Connectors is bringing the person's own connectors, MCP servers the
	// agent's account has (claude.ai's Gmail and Calendar, for Claude
	// Code), besides the bot's tools.
	Connectors bool
	// Agents is running the subagents Options.Agents defines.
	Agents bool
	// Effort is honouring Turn.Effort.
	Effort bool
}

// Missing returns the capabilities needs names that c lacks, by name.
func (c Capabilities) Missing(needs Capabilities) []string {
	var missing []string
	for _, capability := range []struct {
		name       string
		need, have bool
	}{
		{"steering", needs.Steering, c.Steering},
		{"connectors", needs.Connectors, c.Connectors},
		{"agents", needs.Agents, c.Agents},
		{"effort", needs.Effort, c.Effort},
	} {
		if capability.need && !capability.have {
			missing = append(missing, capability.name)
		}
	}
	return missing
}

// Options are what the runtime gives a harness as it makes it.
type Options struct {
	// Home is a folder of the bot's the harness may keep its own state in,
	// such as its login and conversations: the runtime keeps no tool call
	// from writing it, except where Protected.MayWrite says.
	Home string
	// WorkDir is the folder the agent works in.
	WorkDir string
	// Instructions are added to the agent's system prompt.
	Instructions string
	// BotTools is the runtime's MCP server: the bot's own tools, which
	// every turn has.
	BotTools MCPServer
	// Agents are subagents the agent may hand work to, where the harness
	// has Capabilities.Agents.
	Agents []Agent
	// Env is added to the agent's environment, and so to its tool calls'
	// and the gate's.
	Env []string
	// Command is the bot's own command as the person types it in a
	// terminal, for the line telling them how to sign the agent in.
	Command string
	// Gate is the bot's gate, for a harness that asks it in process; one
	// that reaches it from a hook of its own (HookFunc) asks it there.
	Gate Gate
}

// MCPServer is an MCP server the agent starts over standard input and
// output.
type MCPServer struct {
	// Name is the server's name, which its tools are named by (Naming).
	Name string
	// Command is its command line.
	Command []string
}

// Agent is a subagent: a name the agent hands work to, what it is for,
// its instructions, and its model and effort, the harness's defaults when
// empty.
type Agent struct {
	Name        string
	Description string
	Prompt      string
	Model       string
	Effort      string
	// Tools, when set, are the only tools it has, by name (Naming).
	Tools []string
}

// Protected are a harness's own files and environment, kept out of every
// tool call's reach.
type Protected struct {
	// NoRead are files and folders no tool call may read: its secrets.
	NoRead []string
	// NoWrite are files and folders no tool call may change, and MayWrite
	// folders inside them it may, such as the agent's memory.
	NoWrite  []string
	MayWrite []string
	// Names are names a shell command may not hold, in any case, such as a
	// settings file's.
	Names []string
	// Unset are environment variables removed before every shell command,
	// such as the agent's sign-in token.
	Unset []string
	// DenyNamed are names no tool call may make under a folder: the agent
	// reads settings or skills from a folder of that name anywhere in it.
	DenyNamed map[string][]string
}

// HookFunc serves the gate to a harness that reaches it from a process of
// its own, started before each tool call (Claude Code's hook, say):
// it reads the call from in in the harness's own format, asks decide, and
// writes the decision to out in that format. The bot's program runs it
// when the agent starts it as its gate.
type HookFunc func(ctx context.Context, in io.Reader, out io.Writer, decide func(context.Context, ToolCall) (Decision, error)) error
