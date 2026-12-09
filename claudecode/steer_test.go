package claudecode_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	claude "github.com/diagramtale/botropolis-agent-harness-sdk/claudecode"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
)

// steeredClaude reads the prompt, then a steered message, each replayed
// as --replay-user-messages does and logged, and answers both: in one result naming both, or, given "split", in two results, one
// for each, as when the message arrives just as the turn ends.
const steeredClaude = `#!/bin/sh
uuid() { printf '%s' "$1" | sed 's/.*"uuid":"\([^"]*\)".*/\1/'; }
text() { printf '%s' "$1" | sed 's/.*"text":"\([^"]*\)".*/\1/'; }
log="$(dirname "$0")/frames"
read -r first
printf '%s\n' "$first" >> "$log"
printf '%s\n' "$first"
read -r second
printf '%s\n' "$second" >> "$log"
printf '%s\n' "$second"
if [ -f "$(dirname "$0")/split" ]; then
  printf '{"type":"result","result":"%s","is_error":false,"session_id":"s1","user_message_uuids":["%s"]}\n' "$(text "$first")" "$(uuid "$first")"
  printf '{"type":"result","result":"%s","is_error":false,"session_id":"s1","user_message_uuids":["%s"]}\n' "$(text "$second")" "$(uuid "$second")"
else
  printf '{"type":"result","result":"%s and %s","is_error":false,"session_id":"s1","user_message_uuids":["%s","%s"]}\n' "$(text "$first")" "$(text "$second")" "$(uuid "$first")" "$(uuid "$second")"
fi
cat > /dev/null
`

// steeringProgram is the last steered turn's program.
var steeringProgram string

func steered(t *testing.T, split bool) (harness.Result, *harness.Steering, bool) {
	t.Helper()
	l, folder := launcher(t)
	if err := os.WriteFile(l.Program, []byte(steeredClaude), 0o700); err != nil {
		t.Fatal(err)
	}
	steeringProgram = l.Program
	if split {
		_ = os.WriteFile(filepath.Join(folder, "split"), nil, 0o600)
	}
	steering := &harness.Steering{}
	results := make(chan harness.Result, 1)
	go func() {
		result, err := l.Run(context.Background(), harness.Turn{Prompt: "add the dentist", Steering: steering})
		if err != nil {
			t.Error(err)
		}
		results <- result
	}()
	offered := false
	for deadline := time.Now().Add(5 * time.Second); !offered && time.Now().Before(deadline); {
		offered = steering.Offer("m2", "and the haircut")
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case result := <-results:
		return result, steering, offered
	case <-time.After(5 * time.Second):
		t.Fatal("the turn did not end once both were answered")
	}
	return harness.Result{}, nil, false
}

// A message written into a running turn is answered by
// it: one result naming both; the turn then ends and takes no more.
func TestAMessageSteeredIntoATurnIsAnsweredByIt(t *testing.T) {
	result, steering, offered := steered(t, false)
	if !offered || result.Text != "add the dentist and and the haircut" || len(result.Answers) != 1 {
		t.Fatalf("offered %v, result = %+v", offered, result)
	}
	if !result.Answered(harness.PromptID) || !result.Answered("m2") {
		t.Fatalf("answered = %+v", result.Answers)
	}
	if steering.Offer("m3", "too late") {
		t.Fatal("an ended turn took a message")
	}
}

// A steered message the first result does not name is
// answered by the next, and both answers are kept.
func TestASteeredMessageLeftByOneResultGetsTheNext(t *testing.T) {
	result, _, offered := steered(t, true)
	if !offered || len(result.Answers) != 2 || result.Answers[0].Text != "add the dentist" || result.Answers[1].Text != "and the haircut" {
		t.Fatalf("offered %v, result = %+v", offered, result)
	}
	if !slices.Equal(result.Answers[1].Answered, []string{"m2"}) || result.Text != "and the haircut" {
		t.Fatalf("answers = %+v", result.Answers)
	}
}

// A turn's arguments speak stream-json, replaying user messages, so each
// result names what it answered.
func TestATurnSpeaksStreamJSON(t *testing.T) {
	l, _ := launcher(t)
	args, err := l.Args(harness.Turn{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--input-format", "--replay-user-messages", "--verbose"} {
		if !slices.Contains(args, want) {
			t.Errorf("no %s in %q", want, args)
		}
	}
	if i := slices.Index(args, "--output-format"); i < 0 || args[i+1] != "stream-json" {
		t.Errorf("output format in %q", args)
	}
}

// The frames carry real version 4 UUIDs, the
// session once known, and parent_tool_use_id null, as the Agent SDK's do.
func TestFramesCarryVersion4UUIDs(t *testing.T) {
	_, steering, _ := steered(t, false)
	data, err := os.ReadFile(filepath.Join(filepath.Dir(steeringProgram), "frames"))
	if err != nil {
		t.Fatal(err)
	}
	v4 := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 || !slices.Equal(steering.Written(), []string{harness.PromptID, "m2"}) {
		t.Fatalf("frames = %q, written = %q", lines, steering.Written())
	}
	seen := map[string]bool{}
	for _, line := range lines {
		var frame map[string]any
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatal(err)
		}
		uuid, _ := frame["uuid"].(string)
		if !v4.MatchString(uuid) || seen[uuid] {
			t.Fatalf("uuid %q in %s", uuid, line)
		}
		seen[uuid] = true
		if parent, ok := frame["parent_tool_use_id"]; !ok || parent != nil {
			t.Fatalf("parent_tool_use_id in %s", line)
		}
		if _, ok := frame["session_id"].(string); !ok {
			t.Fatalf("session_id in %s", line)
		}
	}
}

// stuckClaude answers its prompt in a way that names none of the messages
// written: an error result with an empty list ("error"), or a result
// naming an ID of its own ("unnamed"). It replays what it reads, then
// waits for its input to end, as the real one does, and says so.
const stuckClaude = `#!/bin/sh
read -r first
printf '%s\n' "$first"
printf '{"type":"system","subtype":"init","session_id":"s1"}\n'
if [ -f "$(dirname "$0")/error" ]; then
  printf '{"type":"result","subtype":"error_during_execution","result":"overloaded","is_error":true,"session_id":"s1","user_message_uuids":[]}\n'
else
  printf '{"type":"result","result":"done","is_error":false,"session_id":"s1","user_message_uuids":["00000000-0000-4000-8000-000000000000"]}\n'
fi
cat > /dev/null
`

// stuck runs a turn on stuckClaude and fails if it does not end.
func stuck(t *testing.T, mode string, l func(*claude.Launcher)) harness.Result {
	t.Helper()
	launch, folder := launcher(t)
	if err := os.WriteFile(launch.Program, []byte(stuckClaude), 0o700); err != nil {
		t.Fatal(err)
	}
	if mode != "" {
		_ = os.WriteFile(filepath.Join(folder, mode), nil, 0o600)
	}
	launch.AfterResult, launch.TurnLimit = time.Hour, time.Hour
	if l != nil {
		l(&launch)
	}
	results := make(chan harness.Result, 1)
	go func() {
		result, err := launch.Run(context.Background(), harness.Turn{Prompt: "hi"})
		if err != nil {
			t.Error(err)
		}
		results <- result
	}()
	select {
	case result := <-results:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("the turn hung")
	}
	return harness.Result{}
}

// An error result ends the turn, even naming none
// of the messages written.
func TestAnErrorResultEndsTheTurn(t *testing.T) {
	result := stuck(t, "error", nil)
	if !result.IsError || result.Text != "overloaded" || result.Answered(harness.PromptID) {
		t.Fatalf("result = %+v", result)
	}
}

// A result naming none of the messages written
// ends the turn AfterResult later, with nothing printed meanwhile.
func TestAResultNamingNoneEndsTheTurnSoon(t *testing.T) {
	result := stuck(t, "", func(l *claude.Launcher) { l.AfterResult = 100 * time.Millisecond })
	if result.Text != "done" || result.Answered(harness.PromptID) {
		t.Fatalf("result = %+v", result)
	}
}

// And TurnLimit ends any turn.
func TestTurnLimitEndsTheTurn(t *testing.T) {
	result := stuck(t, "", func(l *claude.Launcher) { l.TurnLimit = 100 * time.Millisecond })
	if result.Text != "done" {
		t.Fatalf("result = %+v", result)
	}
}

// Each answer is given to OnAnswer as its result
// is printed.
func TestEachAnswerIsGivenAsItComes(t *testing.T) {
	l, folder := launcher(t)
	_ = os.WriteFile(l.Program, []byte(steeredClaude), 0o700)
	_ = os.WriteFile(filepath.Join(folder, "split"), nil, 0o600)
	steering := &harness.Steering{}
	var given []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := l.Run(context.Background(), harness.Turn{Prompt: "add the dentist", Steering: steering, OnAnswer: func(a harness.Answer) { given = append(given, a.Text) }}); err != nil {
			t.Error(err)
		}
	}()
	for deadline := time.Now().Add(5 * time.Second); !steering.Offer("m2", "and the haircut") && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	<-done
	if !slices.Equal(given, []string{"add the dentist", "and the haircut"}) {
		t.Fatalf("given = %q", given)
	}
}

// hungClaude answers its prompt naming nothing, then hangs on a call that
// never returns, ignoring its input closing; the call runs in a child
// holding its output open, as a stuck tool's would.
const hungClaude = `#!/bin/sh
read -r first
printf '{"type":"result","result":"working","is_error":false,"session_id":"s1","user_message_uuids":[]}\n'
sleep 30
`

// A turn always ends. Past TurnLimit
// its input closes, and KillAfter later Claude Code is killed, even with a
// child left holding its output.
func TestAHungTurnIsKilledAfterItsLimit(t *testing.T) {
	l, _ := launcher(t)
	if err := os.WriteFile(l.Program, []byte(hungClaude), 0o700); err != nil {
		t.Fatal(err)
	}
	l.AfterResult, l.TurnLimit, l.KillAfter = time.Hour, 100*time.Millisecond, 100*time.Millisecond
	done := make(chan harness.Result, 1)
	go func() {
		result, err := l.Run(context.Background(), harness.Turn{Prompt: "hi"})
		if err != nil {
			t.Error(err)
		}
		done <- result
	}()
	select {
	case result := <-done:
		if result.Text != "working" || !result.IsError {
			t.Fatalf("result = %+v", result)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the hung turn was never killed")
	}
}

// longLineClaude prints a line longer than the launcher reads, then waits
// on, as a Claude Code blocked writing would.
const longLineClaude = `#!/bin/sh
read -r first
head -c 5000 /dev/zero | tr '\\0' 'x'
printf '\n'
sleep 30
`

// A line past the buffer ends the read,
// and Claude Code is killed rather than waited on.
func TestAnOverlongLineEndsTheTurn(t *testing.T) {
	defer claude.SetMaxLine(1024)()
	l, _ := launcher(t)
	if err := os.WriteFile(l.Program, []byte(longLineClaude), 0o700); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := l.Run(context.Background(), harness.Turn{Prompt: "hi"})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "reading its output") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run blocked on Wait")
	}
}
