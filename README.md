# botropolis-agent-harness-sdk

The agent harness SDK for Botropolis bots that an AI agent thinks for. A
bot's runtime asks the agent to run turns, and puts every tool call the
agent makes through the bot's gate. This SDK is the contract between the
two, and Claude Code's implementation of it.

- `harness/` is the **agent harness contract**: what a bot's runtime
  needs of the agent that thinks for it, as Go interfaces and types. It
  imports only the standard library.
  - `harness/harnesstest/` holds a fake harness for tests and the
    conformance suite every harness passes.
- `claudecode/` is **Claude Code's implementation** of the contract. It
  holds the `claude` CLI launcher, the sign-in token, the PreToolUse gate
  hook and Claude Code's tool names.

The runtime is not part of this SDK. It uses only `harness`, and a bot
chooses its harness in one place, its `main`:

```go
config.Harness = func(o harness.Options) (harness.Harness, error) {
	return claudecode.New(o, claudecode.Config{Program: "claude", Hook: []string{program, "gate"}})
}
```

- How the parts fit: [docs/architecture.md](docs/architecture.md).
- Adding another agent: [docs/writing-a-harness.md](docs/writing-a-harness.md).

## Tests

`go test ./...`, plus `go vet ./...` and `gofmt -l .`. CI runs all three
on Linux and macOS (`.github/workflows/ci.yml`).

`structure_test.go` enforces the import rules between the parts.
