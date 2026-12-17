# botropolis-agent-harness-sdk

The agent harness SDK: the contract between a host (a program that needs
an AI agent to think for it) and the agent harness that runs the agent,
and Claude Code's implementation of it. The host asks the harness to run
turns, and the harness puts every tool call the agent makes through the
host's gate.

- `harness/` is the **agent harness contract**, as Go interfaces and
  types. It imports only the standard library.
  - `harness/wire/` is the contract **over a pipe**: a host starts a
    harness as a program of its own and speaks JSON-RPC to it, so the
    host never imports a harness's code.
  - `harness/harnesstest/` holds a fake harness for tests and the
    conformance suite every harness passes.
- `claudecode/` is **Claude Code's implementation** of the contract: the
  `claude` CLI launcher, the sign-in token, the PreToolUse hook and its
  gate socket, and Claude Code's tool names.
- `cmd/claude-harness/` is the **program** serving `claudecode` over the
  pipe. Each release attaches it, built for macOS (arm64, amd64) and
  Linux (amd64).
- `codex/` is **OpenAI Codex CLI's implementation**, and
  `cmd/codex-harness/` its program, released alike. Codex's own tools are
  turned off: its only tools are MCP servers, each behind a proxy of
  `harness/mcpgate/` that puts every call to the host's gate first.

A host depends on the contract alone, and picks a harness by the command
line it starts:

```go
h, err := wire.Start(ctx, wire.Launcher{Command: []string{"claude-harness", "serve", "--profile", "work"}}, harness.Options{
	WorkDir:   dir,
	HostTools: harness.MCPServer{Name: "host", Command: []string{hostProgram, "mcp"}},
	Gate:      gate,
})
```

## claude-harness

```
claude-harness serve [--profile NAME] [--claude PATH]   serve the contract on stdin/stdout
claude-harness hook                                      Claude Code's PreToolUse hook (run by serve)
claude-harness login [--profile NAME] [--token]          sign a profile in to Claude
claude-harness status [--profile NAME]                   say how a profile is signed in
claude-harness version                                   print the version
```

A profile is a Claude sign-in and configuration of its own, in
`~/.claude-harness/NAME` (`$CLAUDE_HARNESS_HOME/NAME`); `default` when
none is named. Every host served under one profile shares its sign-in.
`login` signs in with the claude.ai login, which brings the person's
connectors; `login --token` with a long-lived token from
`claude setup-token`, kept in the macOS Keychain. A host can do both
without a terminal through `harness.Setup`: `serve` installs Claude Code
when it isn't there, and signs the profile in with a link and a code.

The `default` profile first reuses the machine's own Claude Code sign-in,
the one `claude` uses with no `CLAUDE_CONFIG_DIR` (`~/.claude`), when it
is signed in there: turns then run in that configuration, reading none of
its settings files (`--setting-sources project,local`), and tool calls may
not write it, save its conversations. A long-lived token of the profile's
still comes first; a named profile always keeps its own folder.

## codex-harness

```
codex-harness serve [--profile NAME] [--codex PATH]   serve the contract on stdin/stdout
codex-harness login [--profile NAME] [--codex PATH]   sign a profile in to Codex (ChatGPT)
codex-harness status [--profile NAME]                 say whether a profile is signed in
codex-harness version                                 print the version
```

A profile is a Codex folder of its own (`CODEX_HOME`), in
`~/.codex-harness/NAME` (`$CODEX_HARNESS_HOME/NAME`). `login` signs in
with ChatGPT by a device code: open the link, sign in, type the code. A
host can do the same without a terminal through `harness.Setup`, whose
`SignInStart.Code` is that code. When Codex isn't there, the host can
have `serve` install it (`Setup.Install`), from its latest GitHub release
for this system, checked against the release's published sha256, into
`~/.codex-harness/bin`. The `default` profile uses the machine's own
Codex sign-in (`~/.codex`) until it has one of its own; Codex then also
reads that folder's `config.toml`, so MCP servers the person set up there
are started with each turn. The hook refuses their tools, but the servers
run: give the profile a sign-in of its own (`login`) to keep them out.

How a turn is gated:

- Codex's shell, web search, browser, image viewing and generation,
  plugin, skill and subagent tools are turned off (Codex 0.156 still offers its
  `collaboration` sub-agent tools whatever the settings; the hook refuses
  them, as it does any tool not an allowed server's), its sandbox is read-only, and it never asks for approval.
- Its tools are MCP servers alone: the host's, each started through
  `codex-harness mcp-proxy`, and a shell of the harness's own
  (`codex-harness mcp-shell`, the `local` server). Each puts every
  `tools/call` to the host's gate over a Unix socket of `serve`'s, and
  believes only the `serve` that started Codex. A refused call never
  reaches its server, and its reason is the call's result.
- Behind that, a PreToolUse hook (`codex-harness hook`) denies any tool
  that is not one of those servers': one of Codex's own that a newer
  Codex adds, or a server of the person's own Codex configuration.

- How the parts fit: [docs/architecture.md](docs/architecture.md).
- Adding another agent: [docs/writing-a-harness.md](docs/writing-a-harness.md).

## Tests

`go test ./...`, plus `go vet ./...` and `gofmt -l .`. CI runs all three
on Linux and macOS, on the owner's self-hosted runners
(`.github/workflows/ci.yml`). A tag `v*` builds and attaches
`claude-harness` and `codex-harness` to its release
(`.github/workflows/release.yml`).

`structure_test.go` enforces the import rules between the parts, and
that the SDK names no host.
