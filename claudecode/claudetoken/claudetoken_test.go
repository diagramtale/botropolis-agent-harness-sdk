package claudetoken_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/diagramtale/botropolis-agent-harness-sdk/claudecode/claudetoken"
)

const token = "sk-ant-oat01-AbC_d-123"

// fakeSecurity is a security program that logs its arguments and standard
// input to log, and prints out for find-generic-password (exiting 44, as
// security does for no item, when out is empty).
func fakeSecurity(t *testing.T, out string) (program, log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "log")
	program = filepath.Join(dir, "security")
	script := `#!/bin/sh
echo "ARGS $*" >> "` + log + `"
if [ "$1" = "-i" ]; then cat >> "` + log + `"; exit 0; fi
if [ -z "` + out + `" ]; then exit 44; fi
echo "` + out + `"
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return program, log
}

// The token goes to security on stdin, never in its arguments.
func TestStoreOnStdin(t *testing.T) {
	program, log := fakeSecurity(t, "")
	if err := (claudetoken.Keychain{Security: program, Account: "me"}).Store(token); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(log)
	var args, stdin []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.HasPrefix(line, "ARGS ") {
			args = append(args, line)
		} else {
			stdin = append(stdin, line)
		}
	}
	if strings.Contains(strings.Join(args, "\n"), token) {
		t.Fatalf("the token is on security's command line: %q", args)
	}
	want := `add-generic-password -U -s "com.diagramtale.bots.claude-token" -a "me" -w "` + token + `"`
	if len(stdin) != 1 || stdin[0] != want {
		t.Fatalf("stdin = %q, want %q", stdin, want)
	}
}

func TestStoreRefusesNonToken(t *testing.T) {
	program, log := fakeSecurity(t, "")
	err := (claudetoken.Keychain{Security: program, Account: "me"}).Store(`sk-ant-oat01-x" -w "y`)
	if err == nil {
		t.Fatal("stored a value that is not a token")
	}
	if _, statErr := os.Stat(log); statErr == nil {
		t.Fatal("security ran for a refused value")
	}
}

// The token is read back.
func TestReadToken(t *testing.T) {
	program, log := fakeSecurity(t, token)
	got, err := (claudetoken.Keychain{Security: program, Account: "me"}).Read()
	if err != nil || got != token {
		t.Fatalf("Read = %q, %v", got, err)
	}
	data, _ := os.ReadFile(log)
	if !strings.Contains(string(data), "find-generic-password -s com.diagramtale.bots.claude-token -a me -w") {
		t.Fatalf("security ran as %q", data)
	}
}

// No item is no token, and no error.
func TestNoTokenIsNotAnError(t *testing.T) {
	program, _ := fakeSecurity(t, "")
	got, err := (claudetoken.Keychain{Security: program, Account: "me"}).Read()
	if err != nil || got != "" {
		t.Fatalf("Read = %q, %v", got, err)
	}
}

type keep struct{ token string }

func (k *keep) Store(token string) error { k.token = token; return nil }

// Setup runs claude setup-token, then keeps the token pasted.
func TestSetupRunsSetupTokenAndKeepsPasted(t *testing.T) {
	ran, hidden, shown := false, false, false
	k := &keep{}
	var out bytes.Buffer
	s := claudetoken.Setup{In: strings.NewReader("  " + token + "\n"), Out: &out, Keychain: k,
		SetupToken: func(context.Context) error { ran = true; return nil },
		Hide:       func() func() { hidden = true; return func() { shown = true } }}
	if err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !ran || !hidden || !shown {
		t.Fatalf("setup-token ran %v, echo hidden %v and restored %v", ran, hidden, shown)
	}
	if k.token != token {
		t.Fatalf("kept %q", k.token)
	}
	if !strings.Contains(out.String(), "Claude is signed in for every bot on this Mac.") {
		t.Fatalf("output: %q", out.String())
	}
}

// The token is never printed by setup.
func TestSetupNeverPrintsToken(t *testing.T) {
	var out bytes.Buffer
	s := claudetoken.Setup{In: strings.NewReader(token + "\n"), Out: &out, Keychain: &keep{},
		SetupToken: func(context.Context) error { return nil }}
	if err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), token) {
		t.Fatalf("setup printed the token: %q", out.String())
	}
}

// What isn't a token is refused, and nothing is kept.
func TestSetupRejectsNonToken(t *testing.T) {
	for _, in := range []string{"", "\n", "hello\n", "sk-ant-api03-abc\n"} {
		k := &keep{}
		s := claudetoken.Setup{In: strings.NewReader(in), Out: &bytes.Buffer{}, Keychain: k,
			SetupToken: func(context.Context) error { return nil }}
		if err := s.Run(context.Background()); err == nil || k.token != "" {
			t.Fatalf("%q: err %v, kept %q", in, err, k.token)
		}
	}
	k := &keep{}
	s := claudetoken.Setup{In: strings.NewReader(token + "\n"), Out: &bytes.Buffer{}, Keychain: k,
		SetupToken: func(context.Context) error { return errors.New("cancelled") }}
	if err := s.Run(context.Background()); err == nil || k.token != "" {
		t.Fatalf("a failed setup-token: err %v, kept %q", err, k.token)
	}
}

func TestNotSignedInNamesCommand(t *testing.T) {
	if got := claudetoken.NotSignedIn("mybot"); got != "Claude isn't signed in: run `mybot claude-setup` on this Mac." {
		t.Fatal(got)
	}
}

// A read that hangs (a locked Keychain) counts as
// no token after Timeout, instead of holding the turn.
func TestReadTimesOut(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "security")
	if err := os.WriteFile(program, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	got, err := (claudetoken.Keychain{Security: program, Account: "me", Timeout: 200 * time.Millisecond}).Read()
	if err != nil || got != "" {
		t.Fatalf("Read = %q, %v; want no token", got, err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("Read took %v", took)
	}
}

// No test reads the real login Keychain.
func TestTestsNeverReadTheRealKeychain(t *testing.T) {
	if got, err := claudetoken.Read(); err == nil || got != "" {
		t.Fatalf("Read in a test = %q, %v; want refused", got, err)
	}
}
