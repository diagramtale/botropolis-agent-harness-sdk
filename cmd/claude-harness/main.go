// Command claude-harness is Claude Code as a harness program: a host
// starts `claude-harness serve` and speaks the harness contract to it over
// its standard input and output (package harness/wire).
//
// Usage:
//
//	claude-harness serve [--profile NAME] [--claude PATH]
//	claude-harness hook
//	claude-harness login [--profile NAME] [--token] [--claude PATH]
//	claude-harness status [--profile NAME]
//	claude-harness version
//
// A profile is a Claude sign-in and configuration of its own, kept in
// ~/.claude-harness/NAME ($CLAUDE_HARNESS_HOME/NAME), "default" when none
// is named: every host served under one profile shares its sign-in. Sign a
// profile in once with login: with the claude.ai login, which brings the
// person's connectors, or with --token, a long-lived token kept in the
// macOS Keychain.
//
// serve runs Claude Code's turns; hook is what Claude Code runs before
// every tool call, reaching serve's gate. Neither is for a person to run.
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

	"github.com/diagramtale/botropolis-agent-harness-sdk/claudecode"
	"github.com/diagramtale/botropolis-agent-harness-sdk/claudecode/claudetoken"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/wire"
)

// version is set at release: -ldflags "-X main.version=v0.2.0".
var version = "dev"

// HomeEnv names the folder holding the profiles, ~/.claude-harness when
// unset.
const HomeEnv = "CLAUDE_HARNESS_HOME"

// DefaultProfile is the profile when none is named.
const DefaultProfile = "default"

const usage = `usage:
  claude-harness serve [--profile NAME] [--claude PATH]   serve the harness contract on stdin/stdout
  claude-harness hook                                      Claude Code's PreToolUse hook (run by serve)
  claude-harness login [--profile NAME] [--token]          sign a profile in to Claude
  claude-harness status [--profile NAME]                   say how a profile is signed in
  claude-harness version                                   print the version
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
		if err = claudecode.RunHook(ctx, stdin, stdout); err != nil {
			// Status 2 makes Claude Code block the call.
			fmt.Fprintln(stderr, "claude-harness hook:", err)
			return 2
		}
	case "login":
		err = login(ctx, rest, stdin, stdout, stderr)
	case "status":
		var signedIn bool
		signedIn, err = status(rest, stdout, stderr)
		if err == nil && !signedIn {
			return 1
		}
	case "version", "--version":
		fmt.Fprintln(stdout, "claude-harness", version)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
	default:
		fmt.Fprintf(stderr, "claude-harness: no command %q\n%s", command, usage)
		return 2
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 2
		}
		fmt.Fprintln(stderr, "claude-harness:", err)
		return 1
	}
	return 0
}

// profileName is a profile's name: a folder name, no path.
var profileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// profile is a profile's folder, and how its Claude is run and signed in.
type profile struct {
	name   string
	dir    string
	claude string
}

// flags reads the flags common to the commands: --profile and, where
// asked, --claude.
func flags(name string, args []string, stderr io.Writer, more func(*flag.FlagSet)) (profile, error) {
	set := flag.NewFlagSet("claude-harness "+name, flag.ContinueOnError)
	set.SetOutput(stderr)
	p := profile{}
	set.StringVar(&p.name, "profile", DefaultProfile, "the profile: its sign-in and Claude configuration")
	set.StringVar(&p.claude, "claude", "claude", "the claude program")
	if more != nil {
		more(set)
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
	home := os.Getenv(HomeEnv)
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return p, err
		}
		home = filepath.Join(user, ".claude-harness")
	}
	p.dir = filepath.Join(home, p.name)
	return p, nil
}

// configDir is Claude Code's configuration of the profile.
func (p profile) configDir() string { return filepath.Join(p.dir, "claude") }

// keychain is where the profile's token is kept.
func (p profile) keychain() claudetoken.Keychain { return keychainOf(p.name) }

// keychainOf is the Keychain item of a profile, the login Keychain's;
// a test gives a stand-in security program.
var keychainOf = func(profile string) claudetoken.Keychain {
	return claudetoken.Keychain{Account: profile}
}

// loginCommand is the command signing the profile in.
func (p profile) loginCommand() string {
	if p.name == DefaultProfile {
		return "claude-harness login"
	}
	return "claude-harness login --profile " + p.name
}

// launcher is the profile's Claude Code, for signing in and its status.
func (p profile) launcher() claudecode.Launcher {
	return claudecode.Launcher{Program: p.claude, ConfigDir: p.configDir(), WorkDir: p.dir, Token: p.keychain().Read, MachineLogin: p.machineLogin()}
}

// machineLogin is whether the profile uses the machine's own Claude Code
// sign-in when it is signed in there: the default profile does, a named
// one keeps its own.
func (p profile) machineLogin() bool { return p.name == DefaultProfile }

func serve(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer, stderr io.Writer) error {
	p, err := flags("serve", args, stderr, nil)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.configDir(), 0o700); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	log.SetOutput(stderr)
	log.SetPrefix("claude-harness: ")
	return wire.Serve(ctx, stdin, stdout, func(_ context.Context, options harness.Options) (harness.Harness, error) {
		return claudecode.New(options, claudecode.Config{
			Program:      p.claude,
			ConfigDir:    p.configDir(),
			Hook:         []string{self, "hook"},
			Token:        p.keychain().Read,
			MachineLogin: p.machineLogin(),
			SignIn:       "Claude isn't signed in: run `" + p.loginCommand() + "`.",
		})
	})
}

func login(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer, stderr io.Writer) error {
	var token bool
	p, err := flags("login", args, stderr, func(set *flag.FlagSet) {
		set.BoolVar(&token, "token", false, "sign in with a long-lived token (claude setup-token), kept in the macOS Keychain")
	})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.configDir(), 0o700); err != nil {
		return err
	}
	if token {
		setup := claudetoken.Terminal(p.claude)
		setup.In, setup.Out = stdin, stdout
		setup.Keychain = p.keychain()
		return setup.Run(ctx)
	}
	fmt.Fprintf(stdout, "Claude opens in profile %s: sign in with /login, then /exit.\n", p.name)
	if err := p.launcher().Login(ctx); err != nil {
		return err
	}
	_, err = status([]string{"--profile", p.name}, stdout, stderr)
	return err
}

// status says how the profile is signed in, and whether it is.
func status(args []string, stdout io.Writer, stderr io.Writer) (bool, error) {
	p, err := flags("status", args, stderr, nil)
	if err != nil {
		return false, err
	}
	l := p.launcher()
	switch l.SignIn() {
	case claudecode.SignInToken:
		fmt.Fprintf(stdout, "Profile %s is signed in with a long-lived Claude token.\n", p.name)
	case claudecode.SignInMachine:
		if who, _ := l.MachineAccount(); who != "" {
			fmt.Fprintf(stdout, "Profile %s uses this machine's Claude Code sign-in (%s).\n", p.name, who)
		} else {
			fmt.Fprintf(stdout, "Profile %s uses this machine's Claude Code sign-in.\n", p.name)
		}
	case claudecode.SignInLogin:
		fmt.Fprintf(stdout, "Profile %s is signed in as %s.\n", p.name, l.Account())
	default:
		fmt.Fprintf(stdout, "Profile %s isn't signed in: run `%s`.\n", p.name, p.loginCommand())
		return false, nil
	}
	return true, nil
}
