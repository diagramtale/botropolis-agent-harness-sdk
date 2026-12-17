// Command opencode-harness is OpenCode as a harness program: a host
// starts `opencode-harness serve` and speaks the harness contract to it
// over its standard input and output (package harness/wire).
//
// Usage:
//
//	opencode-harness serve [--profile NAME] [--opencode PATH]
//	opencode-harness login [--profile NAME] [--opencode PATH] [--account ACCOUNT]
//	opencode-harness status [--profile NAME]
//	opencode-harness version
//
// A profile is an OpenCode sign-in and folder of its own, kept in
// ~/.opencode-harness/NAME ($OPENCODE_HARNESS_HOME/NAME), "default" when
// none is named: every host served under one profile shares its sign-in.
// Sign a profile in once with login, or from the host's setup, to
// ChatGPT (chatgpt, the default), GitHub Copilot (github-copilot) or
// OpenCode Zen (opencode-zen).
//
// serve runs OpenCode's turns. OpenCode starts the program again as each
// MCP server's proxy (mcp-proxy) and as the shell (mcp-shell): neither is
// for a person to run.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/mcpgate"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/wire"
	"github.com/diagramtale/botropolis-agent-harness-sdk/opencode"
)

// version is set at release: -ldflags "-X main.version=v0.2.0".
var version = "dev"

// HomeEnv names the folder holding the profiles, ~/.opencode-harness when
// unset.
const HomeEnv = "OPENCODE_HARNESS_HOME"

// DefaultProfile is the profile when none is named.
const DefaultProfile = "default"

const usage = `usage:
  opencode-harness serve [--profile NAME] [--opencode PATH]   serve the harness contract on stdin/stdout
  opencode-harness login [--profile NAME] [--opencode PATH] [--account chatgpt|github-copilot|opencode-zen]
                                                              sign a profile in
  opencode-harness status [--profile NAME]                    say whether a profile is signed in
  opencode-harness version                                    print the version
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout io.Writer, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	command, rest := args[0], args[1:]
	var err error
	switch command {
	case "serve":
		err = serve(ctx, rest, stdin, stdout, stderr)
	case "mcp-proxy":
		// opencode-harness mcp-proxy NAME -- COMMAND...
		if len(rest) < 3 || rest[1] != "--" {
			err = errors.New("mcp-proxy takes NAME -- COMMAND...")
			break
		}
		err = mcpgate.Proxy(ctx, rest[0], rest[2:], stdin, stdout)
	case "mcp-shell":
		if len(rest) != 1 {
			err = errors.New("mcp-shell takes NAME")
			break
		}
		err = mcpgate.Shell(ctx, rest[0], stdin, stdout)
	case "login":
		err = login(ctx, rest, stdout, stderr)
	case "status":
		var signedIn bool
		signedIn, err = status(rest, stdout, stderr)
		if err == nil && !signedIn {
			return 1
		}
	case "version", "--version":
		fmt.Fprintln(stdout, "opencode-harness", version)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
	default:
		fmt.Fprintf(stderr, "opencode-harness: no command %q\n%s", command, usage)
		return 2
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 2
		}
		fmt.Fprintln(stderr, "opencode-harness:", err)
		return 1
	}
	return 0
}

// installFolder is the folder beside the profiles that Install puts
// OpenCode in (~/.opencode-harness/bin): no profile takes its name.
const installFolder = "bin"

// profileName is a profile's name: a folder name, no path.
var profileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// profile is a profile's folder, the opencode program it runs, and the
// account login signs it in to.
type profile struct {
	name     string
	dir      string
	opencode string
	account  string
}

func flags(name string, args []string, stderr io.Writer) (profile, error) {
	set := flag.NewFlagSet("opencode-harness "+name, flag.ContinueOnError)
	set.SetOutput(stderr)
	p := profile{}
	set.StringVar(&p.name, "profile", DefaultProfile, "the profile: its sign-in and OpenCode folder")
	set.StringVar(&p.opencode, "opencode", "", "the opencode program")
	if name == "login" {
		set.StringVar(&p.account, "account", "chatgpt", "the account: chatgpt, github-copilot or opencode-zen")
	}
	if err := set.Parse(args); err != nil {
		return p, err
	}
	if set.NArg() > 0 {
		return p, fmt.Errorf("%s takes no argument %q", name, set.Arg(0))
	}
	if !profileName.MatchString(p.name) {
		return p, fmt.Errorf("%q is not a profile name: letters, digits, '.', '_' and '-'", p.name)
	}
	if p.name == installFolder {
		return p, fmt.Errorf("%q is not a profile name: OpenCode is installed in that folder", p.name)
	}
	home := os.Getenv(HomeEnv)
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return p, err
		}
		home = filepath.Join(user, ".opencode-harness")
	}
	p.dir = filepath.Join(home, p.name)
	return p, nil
}

// data is the profile's OpenCode folder.
func (p profile) data() string { return filepath.Join(p.dir, "opencode") }

func (p profile) loginCommand() string {
	if p.name == DefaultProfile {
		return "opencode-harness login"
	}
	return "opencode-harness login --profile " + p.name
}

func (p profile) config(self string) opencode.Config {
	return opencode.Config{
		Program: p.opencode,
		Data:    p.data(),
		Self:    []string{self},
		SignIn:  "OpenCode isn't signed in: run `" + p.loginCommand() + "`.",
	}
}

// harnessOf is the profile's harness for signing in and its status, with
// no host behind it.
func (p profile) harnessOf(self string) (*opencode.Harness, error) {
	return opencode.New(harness.Options{Home: p.dir, WorkDir: p.dir, HostTools: harness.MCPServer{Name: "none", Command: []string{"true"}}}, p.config(self))
}

func serve(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer, stderr io.Writer) error {
	p, err := flags("serve", args, stderr)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.data(), 0o700); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	log.SetOutput(stderr)
	log.SetPrefix("opencode-harness: ")
	return wire.Serve(ctx, stdin, stdout, func(_ context.Context, options harness.Options) (harness.Harness, error) {
		return opencode.New(options, p.config(self))
	})
}

func login(ctx context.Context, args []string, stdout io.Writer, stderr io.Writer) error {
	p, err := flags("login", args, stderr)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	h, err := p.harnessOf(self)
	if err != nil {
		return err
	}
	defer h.Close()
	label := ""
	for _, choice := range h.SignInChoices(ctx) {
		if choice.ID == p.account {
			label = choice.Label
		}
	}
	if label == "" {
		return fmt.Errorf("no account %q: chatgpt, github-copilot or opencode-zen", p.account)
	}
	start, err := h.StartSignInWith(ctx, p.account)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Open %s, sign in to %s, and enter the code %s.\n", start.URL, label, start.Code)
	auth, err := h.FinishSignIn(ctx, "")
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Profile %s is signed in (%s).\n", p.name, auth.Who)
	return nil
}

func status(args []string, stdout io.Writer, stderr io.Writer) (bool, error) {
	p, err := flags("status", args, stderr)
	if err != nil {
		return false, err
	}
	self, err := os.Executable()
	if err != nil {
		return false, err
	}
	h, err := p.harnessOf(self)
	if err != nil {
		return false, err
	}
	defer h.Close()
	auth := h.Auth()
	if !auth.SignedIn {
		fmt.Fprintf(stdout, "Profile %s isn't signed in: run `%s`.\n", p.name, p.loginCommand())
		return false, nil
	}
	fmt.Fprintf(stdout, "Profile %s uses %s.\n", p.name, auth.Who)
	return true, nil
}
