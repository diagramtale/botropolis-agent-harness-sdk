// Command codex-harness is OpenAI's Codex CLI as a harness program: a
// host starts `codex-harness serve` and speaks the harness contract to it
// over its standard input and output (package harness/wire).
//
// Usage:
//
//	codex-harness serve [--profile NAME] [--codex PATH]
//	codex-harness login [--profile NAME] [--codex PATH]
//	codex-harness status [--profile NAME]
//	codex-harness version
//
// A profile is a Codex sign-in and folder of its own (CODEX_HOME), kept in
// ~/.codex-harness/NAME ($CODEX_HARNESS_HOME/NAME), "default" when none is
// named: every host served under one profile shares its sign-in. The
// default profile uses the machine's own Codex sign-in (~/.codex) until it
// has one of its own. Sign a profile in once with login, or from the
// host's setup.
//
// serve runs Codex's turns. Codex starts the program again as each MCP
// server's proxy (mcp-proxy), as the shell (mcp-shell) and as its hook
// (hook): none is for a person to run.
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
	"strings"
	"syscall"

	"github.com/diagramtale/botropolis-agent-harness-sdk/codex"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/mcpgate"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/wire"
)

// version is set at release: -ldflags "-X main.version=v0.2.0".
var version = "dev"

// HomeEnv names the folder holding the profiles, ~/.codex-harness when
// unset.
const HomeEnv = "CODEX_HARNESS_HOME"

// DefaultProfile is the profile when none is named.
const DefaultProfile = "default"

const usage = `usage:
  codex-harness serve [--profile NAME] [--codex PATH]   serve the harness contract on stdin/stdout
  codex-harness login [--profile NAME] [--codex PATH]   sign a profile in to Codex (ChatGPT)
  codex-harness status [--profile NAME]                 say whether a profile is signed in
  codex-harness version                                 print the version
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
	case "hook":
		// codex-harness hook --allow a,b,c
		var servers []string
		if len(rest) == 2 && rest[0] == "--allow" {
			servers = strings.Split(rest[1], ",")
		}
		err = codex.RunHook(stdin, stdout, servers)
	case "mcp-proxy":
		// codex-harness mcp-proxy NAME -- COMMAND...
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
		fmt.Fprintln(stdout, "codex-harness", version)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
	default:
		fmt.Fprintf(stderr, "codex-harness: no command %q\n%s", command, usage)
		return 2
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 2
		}
		fmt.Fprintln(stderr, "codex-harness:", err)
		return 1
	}
	return 0
}

// profileName is a profile's name: a folder name, no path.
var profileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// profile is a profile's folder, and the codex program it runs.
type profile struct {
	name  string
	dir   string
	codex string
}

func flags(name string, args []string, stderr io.Writer) (profile, error) {
	set := flag.NewFlagSet("codex-harness "+name, flag.ContinueOnError)
	set.SetOutput(stderr)
	p := profile{}
	set.StringVar(&p.name, "profile", DefaultProfile, "the profile: its sign-in and Codex folder")
	set.StringVar(&p.codex, "codex", "", "the codex program")
	if err := set.Parse(args); err != nil {
		return p, err
	}
	if set.NArg() > 0 {
		return p, fmt.Errorf("%s takes no argument %q", name, set.Arg(0))
	}
	if !profileName.MatchString(p.name) {
		return p, fmt.Errorf("%q is not a profile name: letters, digits, '.', '_' and '-'", p.name)
	}
	home := os.Getenv(HomeEnv)
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return p, err
		}
		home = filepath.Join(user, ".codex-harness")
	}
	p.dir = filepath.Join(home, p.name)
	return p, nil
}

// codexHome is the profile's Codex folder.
func (p profile) codexHome() string { return filepath.Join(p.dir, "codex") }

// machineLogin: the default profile uses the machine's own Codex sign-in
// until it has its own; a named one keeps its own.
func (p profile) machineLogin() bool { return p.name == DefaultProfile }

func (p profile) loginCommand() string {
	if p.name == DefaultProfile {
		return "codex-harness login"
	}
	return "codex-harness login --profile " + p.name
}

func (p profile) config(self string) codex.Config {
	return codex.Config{
		Program:      p.codex,
		CodexHome:    p.codexHome(),
		Self:         []string{self},
		MachineLogin: p.machineLogin(),
		SignIn:       "Codex isn't signed in: run `" + p.loginCommand() + "`.",
	}
}

// harnessOf is the profile's harness for signing in and its status, with
// no host behind it.
func (p profile) harnessOf(self string) (*codex.Harness, error) {
	return codex.New(harness.Options{Home: p.dir, WorkDir: p.dir, HostTools: harness.MCPServer{Name: "none", Command: []string{"true"}}}, p.config(self))
}

func serve(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer, stderr io.Writer) error {
	p, err := flags("serve", args, stderr)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.codexHome(), 0o700); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	log.SetOutput(stderr)
	log.SetPrefix("codex-harness: ")
	return wire.Serve(ctx, stdin, stdout, func(_ context.Context, options harness.Options) (harness.Harness, error) {
		return codex.New(options, p.config(self))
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
	start, err := h.StartSignIn(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Open %s, sign in to ChatGPT, and enter the code %s.\n", start.URL, start.Code)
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
