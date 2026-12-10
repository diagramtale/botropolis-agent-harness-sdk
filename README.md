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

- How the parts fit: [docs/architecture.md](docs/architecture.md).
- Adding another agent: [docs/writing-a-harness.md](docs/writing-a-harness.md).

## Tests

`go test ./...`, plus `go vet ./...` and `gofmt -l .`. CI runs all three
on Linux and macOS (`.github/workflows/ci.yml`). A tag `v*` builds and
attaches `claude-harness` to its release (`.github/workflows/release.yml`).

`structure_test.go` enforces the import rules between the parts, and
that the SDK names no host.
