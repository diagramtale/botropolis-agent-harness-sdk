package wire

import (
	"encoding/json"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// The methods and notifications, by name.
const (
	methodInit         = "init"
	methodRun          = "run"
	methodSteer        = "steer"
	methodCancel       = "cancel"
	methodStarted      = "started"
	methodForget       = "forget"
	methodAuth         = "auth"
	methodCapabilities = "capabilities"
	methodProtected    = "protected"
	methodProbe        = "probe"
	methodNamingCall   = "naming.call"
	methodNamingName   = "naming.name"
	methodNamingShell  = "naming.shell"
	methodDecide       = "decide"
	methodAnswer       = "answer"

	// Setup's (harness.Setup), answered only by a harness that has it.
	methodSetupInstalled  = "setup.installed"
	methodSetupInstall    = "setup.install"
	methodSetupSignIn     = "setup.sign_in"
	methodSetupFinish     = "setup.finish_sign_in"
	methodSetupConnectors = "setup.connectors"
	methodSetupChoices    = "setup.sign_in_choices"
)

// signInParams are setup.sign_in's: the account picked, when the
// harness offers a choice (harness.SignInChooser).
type signInParams struct {
	Choice string `json:"choice,omitempty"`
}

// finishParams are setup.finish_sign_in's: the code is a secret.
type finishParams struct {
	Code string `json:"code"`
}

// initParams opens the pipe: the host's protocol and the harness's
// options, but the gate, which is reached by decide.
type initParams struct {
	Protocol int             `json:"protocol"`
	Options  harness.Options `json:"options"`
}

// initResult is the harness's protocol.
type initResult struct {
	Protocol int `json:"protocol"`
}

// turnParams is a turn (harness.Turn) as run carries it: Steering and
// OnAnswer become whether steer and answer are used, and ID names the
// turn to them.
type turnParams struct {
	ID           string   `json:"id"`
	Prompt       string   `json:"prompt"`
	Model        string   `json:"model,omitempty"`
	Effort       string   `json:"effort,omitempty"`
	Env          []string `json:"env,omitempty"`
	Status       string   `json:"status,omitempty"`
	Fresh        bool     `json:"fresh,omitempty"`
	Label        string   `json:"label,omitempty"`
	Quiet        bool     `json:"quiet,omitempty"`
	Mute         bool     `json:"mute,omitempty"`
	SystemPrompt string   `json:"system_prompt,omitempty"`
	Disallowed   []string `json:"disallowed,omitempty"`
	Steering     bool     `json:"steering,omitempty"`
	Answers      bool     `json:"answers,omitempty"`
}

func toParams(id string, turn harness.Turn) turnParams {
	return turnParams{
		ID: id, Prompt: turn.Prompt, Model: turn.Model, Effort: turn.Effort, Env: turn.Env,
		Status: turn.Status, Fresh: turn.Fresh, Label: turn.Label, Quiet: turn.Quiet, Mute: turn.Mute,
		SystemPrompt: turn.SystemPrompt, Disallowed: turn.Disallowed,
		Steering: turn.Steering != nil, Answers: turn.OnAnswer != nil,
	}
}

func (p turnParams) turn() harness.Turn {
	return harness.Turn{
		Prompt: p.Prompt, Model: p.Model, Effort: p.Effort, Env: p.Env,
		Status: p.Status, Fresh: p.Fresh, Label: p.Label, Quiet: p.Quiet, Mute: p.Mute,
		SystemPrompt: p.SystemPrompt, Disallowed: p.Disallowed,
	}
}

// steerParams is a message into the running turn Turn, as ID; its result
// is whether it was taken.
type steerParams struct {
	Turn string `json:"turn"`
	ID   string `json:"id"`
	Text string `json:"text"`
}

// turnRef names a running turn, for cancel.
type turnRef struct {
	Turn string `json:"turn"`
}

// answerParams is an answer of the running turn Turn, as it comes.
type answerParams struct {
	Turn   string         `json:"turn"`
	Answer harness.Answer `json:"answer"`
}

// probeParams is the call probe puts through the gate.
type probeParams struct {
	Call harness.ToolCall `json:"call"`
}

// namingCallParams are naming.call's.
type namingCallParams struct {
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input,omitempty"`
	Cwd   string          `json:"cwd,omitempty"`
}

// namingNameParams are naming.name's.
type namingNameParams struct {
	Server string `json:"server"`
	Action string `json:"action"`
}

// namingShellParams are naming.shell's, and shellResult its result.
type namingShellParams struct {
	Command string `json:"command"`
}

type shellResult struct {
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}
