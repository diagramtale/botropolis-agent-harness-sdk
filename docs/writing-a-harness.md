# Writing a harness

A harness lets a host run on another agent: Codex, a plain API loop, or
anything else that can run a turn and call tools. Claude Code's
implementation, `claudecode/` with its program `cmd/claude-harness/`, is
the worked example.

## 1. Put it in its own package, and a program

Create `yourharness/`, a package that may import `harness` and nothing of
any host. Keep your agent's own formats (tool names, hook JSON,
environment variables) inside it. `structure_test.go` checks this for
`claudecode`; add the same rule for yours.

Then make it a program, `cmd/your-harness`, whose `serve` command is:

```go
wire.Serve(ctx, os.Stdin, os.Stdout, func(ctx context.Context, o harness.Options) (harness.Harness, error) {
	return yourharness.New(o, yourharness.Config{...})
})
```

A host starts it by its command line, and needs none of your code.
Write only the protocol to standard output; log to standard error, which
the host keeps.

## 2. Implement `harness.Harness`

| Method | What it must do |
|---|---|
| `Run(ctx, turn)` | Run one turn to its end, and return every answer with the messages it answered and the turn's tool calls. With `turn.Fresh`, keep none of the turn. Without it, continue the host's conversation, even across a restart. An error means no answer. |
| `Started`, `Forget` | Report whether a conversation is ongoing, and end it. |
| `Auth` | Say whether a turn can run now; if it can't, give the one line telling the person how to sign in, naming your own program's command. |
| `Capabilities` | Say what you support honestly. A host won't start on a harness lacking something it needs. |
| `Naming` | Turn your tool names into `harness.ToolCall` (kind, command, paths, pattern, MCP server and action). For a write or an edit, give the `Content` the file would hold once it ran, or nil when you can't say. Name the host's MCP tools, and give a shell call for a command. |
| `Protected` | List your own files and variables, such as your login, settings and token: no tool call may touch them. List your programs in `NoExec` (the agent's, and your hook's): a shell command running one would run a turn no gate stands before. The host reads `Protected` once, at start: if your `Setup.Install` can put your agent in place while the host runs, list where it installs whether it is there yet or not. |
| `Probe(ctx, call)` | Put a call through your real path to the gate and return the decision. If the gate can't be reached, return an error or a refusal. |

**`harness.Setup`, optional.** Implement it, and say `Setup` in your
`Capabilities`, so a host can install and sign your agent in with no
terminal: `Installed`, `Install` (for this user, no admin rights; one
at a time), `StartSignIn` (the page to open, and whether it gives a
code), `FinishSignIn(code)` (the code is a secret: never log it nor put
it in an error) and `Connectors`. Your program must start without your
agent installed, answering `Installed` and `Install`. If your agent signs
in to one of several accounts, also implement `harness.SignInChooser`:
`SignInChoices` lists them, and `StartSignInWith` starts the one the
person picks, as OpenCode's harness does (`opencode/`).

If your harness holds anything to release, such as a socket, make it an
`io.Closer`: `wire.Serve` closes it as the host goes.

Your constructor takes `harness.Options` plus a config of your own (see
`claudecode.New`):
- run in `Options.WorkDir`, and keep your state under `Options.Home` or a
  folder of your program's own (a profile);
- add `Options.Instructions` to the system prompt;
- give the agent the MCP server in `Options.HostTools`, and the host's
  other servers in `Options.Servers`, whose tools are connectors;
- pass `Options.Env` to every process you start;
- with `Options.Connectors`, sign in as the person where you can, so their
  own connectors come too.

## 3. Put every tool call through the gate

This is the one rule with no exceptions:
- Every tool call your agent makes is decided by `Options.Gate` before it
  runs.
- If the gate says no, the call doesn't run, and `Decision.Reason` goes
  back to the agent as the call's result.
- If the gate gives a `Decision.Command`, that command runs instead of
  the agent's.
- If you can't reach the gate, refuse the call.
- If your agent can't be gated, `New` must return an error instead of a
  harness.

Set each call's `Held` and `Conversation` from the turn's environment
(`turn.Env`, by `harness.HeldEnv` and `harness.ConversationEnv`), never
from anything the agent says.

How you reach the gate is your harness's own business:
- **Through MCP alone**, as Codex and OpenCode do (`codex/`, `opencode/`): turn your agent's own
  tools off and give it only MCP servers, each behind a proxy of
  `harness/mcpgate` (`mcpgate.Proxy`), with `mcpgate.Shell` as its shell.
  Each proxy asks the gate over a socket your program serves
  (`mcpgate.Listen`) before a call goes on.
- **In process**: call `Options.Gate.Decide` directly.
- **Out of process**, as Claude Code does: your agent starts a hook
  before each call. Claude Code's hook is `claude-harness hook`. It hands
  the agent's input, with the turn's `Held` and `Conversation` from its
  environment, to the `serve` process over a Unix socket. `serve` asks
  `Options.Gate` and the hook prints the answer in Claude Code's format.
  The hook checks that the process holding the socket is the `serve`
  that started the agent, and blocks the call when it can't reach it.

## 4. Steering (optional)

If your agent can take messages while a turn runs, call
`turn.Steering.Attach(write, prompt)` as the turn starts, and
`turn.Steering.Detach()` once it can take no more. Each answer's
`Answered` lists the IDs of the messages it answered. `harness.PromptID`
is the prompt's ID. If your agent can't take messages, set
`Capabilities.Steering` to false and never attach. Over the wire, the
host's messages reach your turn's `Steering` by `steer`.

## 5. Pass the conformance suite, in process and over the wire

```go
func TestMyHarnessConforms(t *testing.T) {
	harnesstest.Conformance(t, func(t *testing.T, o harness.Options, gate harness.Gate) harness.Harness {
		// your harness, over a stand-in agent that answers with the
		// prompt's text, o.Gate set to gate (nil: unreachable)
	})
}
```

The stand-in agent also makes one tool call: given a prompt
`run: <command>` (`harnesstest.RunPrefix`), it calls your harness's
shell tool with that command, by the same path a real agent's calls
take. Your harness puts the call through the gate, and runs it as the
gate decides. The suite checks that the gate saw the call, that a
refused call does not run and its reason is the call's result in
`Result.Calls`, that a command the gate gives instead is the one that
runs, and that with no gate the call does not run.

Run it over the wire too, with your program started by `wire.Start`:
`cmd/claude-harness/main_test.go` does, its test binary serving as the
program, as a stand-in `claude` that runs the PreToolUse hook from
`--settings` the way Claude Code does, and as the hook.
`claudecode/conformance_test.go` runs it in process. For a `Fake`,
`harnesstest.StandIn` is the stand-in, and `harness/wire/wire_test.go`
runs it over the wire.
