# Architecture

```
            bot's main (the one place a harness is chosen)
              │                         │
              ▼                         ▼
        bot runtime  ──uses──▶  harness  ◀──implements──  claudecode
     (not in this SDK)         (contract)                 (Claude Code)
```

| Package | What it is | May import |
|---|---|---|
| `harness` | The contract: `Harness`, `Turn`, `Result`, `Steering`, `ToolCall`, `Kind`, `Gate`, `Decision`, `Naming`, `Options`, `Capabilities`, `Auth`, `Protected`, `HookFunc` | the standard library |
| `harness/harnesstest` | A fake `Harness` and `Naming` for tests, and `Conformance`, the suite every harness passes | `harness` |
| `claudecode` | Claude Code as a `Harness`: the launcher, the stream-json steering, `Naming` for Claude Code's tool names, the PreToolUse `Hook`, `Settings`, sign-in (`claudetoken`) | `harness` |

A bot runtime imports `harness`, never `claudecode`. `structure_test.go`
checks these rules. It also checks that no Go code outside `claudecode`
mentions Claude Code's formats.

## A turn

1. A message comes in. The runtime makes a `harness.Turn` and calls
   `Harness.Run`.
   - A message that arrives while the turn runs is offered to the turn's
     `harness.Steering`.
   - A harness without steering refuses the message, and it runs as a
     turn of its own.
2. The harness runs its agent.
   - The agent's tools are the bot's MCP server (`Options.BotTools`)
     and, with `Capabilities.Connectors`, the person's own connectors.
3. Before each tool call runs, the harness puts it through the gate.
   - Claude Code does this with its PreToolUse hook. The hook is the
     bot's own program, run as `<program> gate`. It reads Claude Code's
     JSON, turns it into a `harness.ToolCall` with `claudecode.Naming`,
     and asks the bot's gate (`harness.HookFunc`). It then prints the
     `harness.Decision` back in Claude Code's format.
   - An in-process harness calls `Options.Gate`.
4. The gate judges the call by its `Kind`, `Paths`, `Command`, and for an
   MCP tool `Server` and `Action`. It never looks at a harness's own tool
   names. A shell call it allows may come back with a command to run
   instead (`Decision.Command`).
5. The harness returns a `harness.Result`, and the runtime posts the
   answer.

## What a harness brings besides turns

- `Naming`:
  - turns a name the agent uses into a `ToolCall`, for example when the
    agent asks about a tool by name;
  - names the bot's own tools;
  - makes the shell call a probe uses.
- `Protected`: the harness's own files and environment variables, such as
  Claude Code's configuration folder and its sign-in token. The runtime
  keeps every tool call away from them.
- `Probe`: puts a call through the harness's real path to the gate, so the
  runtime can check, before any turn, that the gate is in the way.
- `Auth`: whether a turn can run now, and if not, the line saying how to
  sign the agent in.
- `Capabilities`: steering, connectors, subagents and effort. A bot names
  what it needs, and the runtime won't start it on a harness that lacks
  any of it.
