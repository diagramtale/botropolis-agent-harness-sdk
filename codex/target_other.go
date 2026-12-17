//go:build !((linux || darwin) && (amd64 || arm64))

package codex

// target is empty: Codex has no release for this system.
const target = ""
