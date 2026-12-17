# Architecture

```
   host ──imports──▶ harness, harness/wire          (the contract only)
     │
     │ starts the program its settings name, and speaks the contract
     │ to it as JSON-RPC over the program's stdin and stdout
     ▼
   claude-harness serve ──imports──▶ claudecode ──implements──▶ harness
     │ runs, one process a turn
     ▼
   claude ──before each tool call──▶ claude-harness hook
                                        │ gate socket
                                        ▼
                                serve ──decide──▶ the host's gate
```

| Package | What it is | May import |
|---|---|---|
| `harness` | The contract: `Harness`, `Turn`, `Result`, `Steering`, `ToolCall`, `Kind`, `Gate`, `Decision`, `Naming`, `Options`, `Capabilities`, `Auth`, `Protected`, `Setup`, `SignInChooser` | the standard library |
| `harness/wire` | The contract over a pipe: `Start` (a host's side, a `Harness` backed by a program) and `Serve` (a program's side, serving any `Harness`) | `harness` |
| `harness/harnesstest` | A fake `Harness` and `Naming` for tests, and `Conformance`, the suite every harness passes | `harness` |
| `claudecode` | Claude Code as a `Harness`: the launcher, the stream-json steering, `Naming` for Claude Code's tool names, the PreToolUse `Hook` and its gate socket, `Settings`, sign-in (`claudetoken`) | `harness` |
| `cmd/claude-harness` | The program: `serve`, `hook`, `login`, `status`, `version` | all of the above |

A host imports `harness` and `harness/wire`, never `claudecode`: the
harness is a program it starts, so a host can be switched to another
harness by starting another program. `structure_test.go` checks these
rules, that no Go code outside Claude Code's harness mentions Claude
Code's formats, and that the SDK's code names no host.

## The wire

JSON-RPC 2.0, one message a line, both ways over the program's standard
input and output. The program's standard error is the host's to log.

| From | Method | What it is |
|---|---|---|
| host | `init` | The protocol version (`wire.Protocol`) and `harness.Options`, but the gate. A version the other side doesn't speak is refused, naming both. |
| host | `run`, `steer`, `cancel` | A turn; a message into the running turn (its result: whether it was taken); a notification ending a running turn. |
| host | `started`, `forget`, `auth`, `capabilities`, `protected`, `probe` | The contract's methods. |
| host | `naming.call`, `naming.name`, `naming.shell` | `harness.Naming`'s methods. |
| host | `setup.installed`, `setup.install`, `setup.sign_in`, `setup.finish_sign_in`, `setup.connectors`, `setup.sign_in_choices` | `harness.Setup`'s methods, of a harness whose capabilities say `setup`; another answers them with an error. `setup.sign_in_choices` lists a `harness.SignInChooser`'s accounts (none for another harness), and `setup.sign_in` takes the one picked as `choice`. The code goes only as `setup.finish_sign_in`'s argument. |
| harness | `decide` | The host's gate on a tool call. |
| harness | `answer` | A notification: an answer of the running turn, as it comes. |

If the program dies, the running turn fails with what it said on its
standard error, and every call after fails. A tool call the harness can't
put to the gate, as when the host has gone, is refused.

## A turn

1. The host makes a `harness.Turn` and calls `Harness.Run`.
   - A message that arrives while the turn runs is offered to the turn's
     `harness.Steering`.
   - A harness without steering refuses the message, and the host runs
     it as a turn of its own.
2. The harness runs its agent.
   - The agent's tools are the host's MCP server (`Options.HostTools`),
     its other servers (`Options.Servers`) and, with
     `Capabilities.Connectors`, the person's own connectors.
3. Before each tool call runs, the harness puts it through the gate.
   - Claude Code does this with its PreToolUse hook,
     `claude-harness hook`. The hook hands Claude Code's JSON to the
     `serve` process that started Claude Code, over a Unix socket in a
     private folder, after checking that the process holding the socket
     is that `serve`. `serve` turns the JSON into a `harness.ToolCall`
     with `claudecode.Naming`, asks `Options.Gate` (over the pipe, the
     host's gate), and the hook prints the `harness.Decision` back in
     Claude Code's format. A hook that can't reach the gate blocks the
     call.
   - An in-process harness calls `Options.Gate`.
4. The gate judges the call by its `Kind`, `Paths`, `Command`, a write's
   or an edit's `Content` (what the file would hold once it ran), and for
   an MCP tool `Server` and `Action`. It never looks at a harness's own tool
   names. A shell call it allows may come back with a command to run
   instead (`Decision.Command`).
5. The harness returns a `harness.Result`.

## What a harness brings besides turns

- `Naming`:
  - turns a name the agent uses into a `ToolCall`, for example when the
    agent asks about a tool by name;
  - names the host's own tools;
  - makes the shell call a probe uses.
- `Protected`: the harness's own files and environment variables, such as
  Claude Code's configuration folder, its sign-in token and its gate
  socket, and its programs (`NoExec`: `claude`, `claude-harness`). The
  host keeps every tool call away from them.
- `Probe`: puts a call through the harness's real path to the gate, so the
  host can check, before any turn, that the gate is in the way.
- `Auth`: whether a turn can run now, and if not, the line saying how to
  sign the agent in (for Claude Code, `claude-harness login`).
- `Capabilities`: steering, connectors, subagents, effort and setup. A
  host names what it needs, and won't start on a harness that lacks any
  of it.
- `Setup` (optional, `harness.SetupOf`): installing and signing the agent
  in with no terminal, for a host set up from a chat app. `Installed`
  and `Install` say whether the agent's program is on this machine and
  install it for this user; `StartSignIn` gives the page the person
  signs in at, and `FinishSignIn` takes the code that page gives;
  `Connectors` names the person's own connectors the agent has. A
  harness whose agent signs in to one of several accounts is also a
  `SignInChooser`: `SignInChoices` lists them and `StartSignInWith`
  starts the one picked. Claude
  Code's runs Anthropic's installer (`claude.ai/install.sh`, into
  `~/.local/bin`), and holds `claude auth login` between the two sign-in
  calls, confirming with `claude auth status`. A harness program starts
  without its agent installed: only `Installed` and `Install` work until
  it is. A `claude` counts as Claude Code only when its `--version` says
  so: one that doesn't, such as a wrapper that refuses to run, is passed
  over for the next place (the PATH, the installers' commands, then the
  newest of `~/.local/share/claude/versions`), and `Install` never runs
  the installer over one in `~/.local/bin`, saying why instead.
