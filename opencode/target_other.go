//go:build !((linux || darwin) && (amd64 || arm64))

package opencode

// target is empty: OpenCode has no release for this system.
const target = ""
