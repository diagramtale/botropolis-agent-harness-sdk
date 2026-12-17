package harness

import "context"

// Setup is how a host installs and signs in a harness's agent without a
// terminal: a person setting a host up from a chat app never opens one.
// It is optional: a host asks for it with SetupOf, and a harness without
// it is set up the way its Auth's SignIn line says.
type Setup interface {
	// Installed says whether the agent's program is found on this
	// machine.
	Installed(ctx context.Context) Install
	// Install installs the agent's program on this machine, for the user
	// the harness runs as, with no terminal and no admin rights, and
	// returns what Installed then says. It may take minutes; ctx ends it.
	// Called while an install is under way, it waits for that one.
	Install(ctx context.Context) (Install, error)
	// StartSignIn starts signing the agent in and returns what the person
	// opens. A second call ends the first sign-in.
	StartSignIn(ctx context.Context) (SignInStart, error)
	// FinishSignIn hands the code the person was given to the sign-in
	// under way, and returns the agent's sign-in once it has taken it; for
	// a sign-in whose SignInStart gave a Code, it takes none and waits for
	// the person to finish at the page. The
	// code is a secret: it is never logged nor part of an error. A code
	// refused ends the sign-in, which StartSignIn starts again.
	FinishSignIn(ctx context.Context, code string) (Auth, error)
	// Connectors are the person's own connectors the agent's account
	// has, by name, such as "Gmail" (Capabilities.Connectors). An error
	// says the harness can't tell.
	Connectors(ctx context.Context) ([]string, error)
}

// Install is whether the agent's program is installed.
type Install struct {
	Installed bool
	// Program names it and its version, for the host to show, such as
	// "Claude Code 2.1.330"; empty when it is not installed.
	Program string
}

// SignInStart is a sign-in under way: what the person opens.
type SignInStart struct {
	// URL is the page the person signs in at.
	URL string
	// NeedsCode is whether the page gives the person a code to bring
	// back, for FinishSignIn.
	NeedsCode bool
	// Code, when set, is a one-time code the person types in at URL,
	// shown beside it, as a device sign-in gives: they bring nothing
	// back, and FinishSignIn, given no code, waits for the sign-in to
	// finish at the page. It is no secret of the agent's: whoever has it
	// can only approve a sign-in the person started.
	Code string `json:",omitempty"`
}

// SignInChoice is one account the agent can sign in to, such as a model
// provider's, for the person to pick before signing in.
type SignInChoice struct {
	// ID names it to StartSignInWith.
	ID string
	// Label is what the person sees, such as "ChatGPT".
	Label string
}

// SignInChooser is optional, on a Setup whose agent signs in to one of
// several accounts: the host shows SignInChoices and starts the one the
// person picks with StartSignInWith, rather than StartSignIn, which
// starts the first.
type SignInChooser interface {
	// SignInChoices are the accounts, the first the one StartSignIn
	// starts; none when the harness can't tell.
	SignInChoices(ctx context.Context) []SignInChoice
	// StartSignInWith starts signing in to the account choice names, as
	// StartSignIn does; a choice not among SignInChoices is refused.
	StartSignInWith(ctx context.Context, choice string) (SignInStart, error)
}

// SetupOf returns h's Setup, when it has one and says so in its
// Capabilities.
func SetupOf(h Harness) (Setup, bool) {
	setup, ok := h.(Setup)
	if !ok || !h.Capabilities().Setup {
		return nil, false
	}
	return setup, true
}
