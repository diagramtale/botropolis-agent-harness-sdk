# Writing a harness

A harness lets a Botropolis bot run on another agent: Codex, a plain API
loop, or anything else that can run a turn and call tools. Claude Code's
implementation, `claudecode/`, is the worked example.

## 1. Put it in its own package

Create `yourharness/`. It may import `harness`, and nothing of a bot's runtime.
`structure_test.go` checks this for `claudecode`; add the same rule for
yours. Keep your agent's own formats (tool names, hook JSON, environment
variables) inside your package.

## 2. Implement `harness.Harness`

| Method | What it must do |
|---|---|
| `Run(ctx, turn)` | Run one turn to its end, and return every answer with the messages it answered and the turn's tool calls. With `turn.Fresh`, keep none of the turn. Without it, continue the bot's conversation, even across a restart. An error means no answer. |
| `Started`, `Forget` | Report whether a conversation is ongoing, and end it. |
| `Auth` | Say whether a turn can run now; if it can't, give the one line telling the person how to sign in. Use `Options.Command` for the bot's own command. |
| `Capabilities` | Say what you support honestly. The runtime won't start a bot that needs something you lack. |
| `Naming` | Turn your tool names into `harness.ToolCall` (kind, command, paths, pattern, MCP server and action). Name the bot's MCP tools, and give a shell call for a command. |
| `Protected` | List your own files and variables, such as your login, settings and token: no tool call may touch them. |
| `Probe(ctx, call)` | Put a call through your real path to the gate and return the decision. If the gate can't be reached, return an error. |

Your constructor takes `harness.Options` plus a config of your own (see
`claudecode.New`):
- run in `Options.WorkDir`, and keep your state under `Options.Home`;
- add `Options.Instructions` to the system prompt;
- give the agent the MCP server in `Options.BotTools`;
- pass `Options.Env` to every process you start.

## 3. Put every tool call through the gate

This is the one rule with no exceptions:
- Every tool call your agent makes is decided by the bot's gate before it
  runs.
- If the gate says no, the call doesn't run, and `Decision.Reason` goes
  back to the agent as the call's result.
- If the gate gives a `Decision.Command`, that command runs instead of
  the agent's.
- If you can't reach the gate, refuse the call.
- If your agent can't be gated, `New` must return an error instead of a
  harness.

There are two ways to reach the gate:
- **Out of process**, as Claude Code does. Your agent starts a hook
  before each call. The hook is the bot's own program, which hands
  your agent's input to `yourharness.Hook(...)`, a `harness.HookFunc`.
  Your `harness.HookFunc` reads your agent's format, asks `decide`, and
  writes the answer back in your agent's format. The runtime adds the
  turn's `Held` approval and `Conversation` from its own environment,
  which the agent can't set.
- **In process**: call `Options.Gate.Decide` directly. Set the call's
  `Held` and `Conversation` from the turn's `Env`, using
  `harness.HeldEnv` and `harness.ConversationEnv`.

## 4. Steering (optional)

If your agent can take messages while a turn runs, call
`turn.Steering.Attach(write, prompt)` as the turn starts, and
`turn.Steering.Detach()` once it can take no more. Each answer's
`Answered` lists the IDs of the messages it answered. `harness.PromptID`
is the prompt's ID. If your agent can't take messages, set
`Capabilities.Steering` to false and never attach.

## 5. Pass the conformance suite

```go
func TestMyHarnessConforms(t *testing.T) {
	harnesstest.Conformance(t, func(t *testing.T, o harness.Options, gate harness.Gate) harness.Harness {
		// your harness, over a stand-in agent that answers with the
		// prompt's text, its gate reaching gate (or nothing, when gate
		// is nil)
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

`claudecode/conformance_test.go` shows one way to do it. The test
binary serves both as a stand-in `claude`, which runs the PreToolUse
hook from `--settings` the way Claude Code does, and as the gate hook.
For a `Fake`, `harnesstest.StandIn` is the stand-in.
