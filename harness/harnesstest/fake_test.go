package harnesstest_test

import (
	"context"
	"strings"
	"testing"

	"github.com/diagramtale/botropolis-agent-harness-sdk/harness"
	"github.com/diagramtale/botropolis-agent-harness-sdk/harness/harnesstest"
)

// The fake keeps the contract it stands in for.
func TestTheFakeConforms(t *testing.T) {
	harnesstest.Conformance(t, func(t *testing.T, _ harness.Options, gate harness.Gate) harness.Harness {
		fake := &harnesstest.Fake{Answer: harnesstest.StandIn}
		if gate != nil {
			fake.Gate = gate
		}
		return fake
	})
}

func TestTheFakesAgentCallsGoThroughTheGate(t *testing.T) {
	fake := &harnesstest.Fake{
		Gate: harnesstest.GateFunc(func(_ context.Context, call harness.ToolCall) harness.Decision {
			return harness.Decision{Allowed: call.Kind == harness.Read, Reason: "only reads"}
		}),
		Answer: func(ctx context.Context, _ harness.Turn, agent *harnesstest.Agent) (harness.Result, error) {
			agent.Call(ctx, "read", harnesstest.Input("path", "a"), "A")
			agent.Call(ctx, "write", harnesstest.Input("path", "a"), "")
			return harness.Result{Text: "done"}, nil
		},
	}
	result, err := fake.Run(context.Background(), harness.Turn{Prompt: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Calls) != 2 || result.Calls[0].Output != "A" || !result.Calls[1].IsError || !strings.Contains(result.Calls[1].Output, "only reads") {
		t.Fatalf("calls = %+v", result.Calls)
	}
	if !result.Answered(harness.PromptID) {
		t.Fatal("the prompt was not answered")
	}
}

func TestMissingCapabilities(t *testing.T) {
	have := harness.Capabilities{Steering: true}
	missing := have.Missing(harness.Capabilities{Steering: true, Connectors: true})
	if len(missing) != 1 || missing[0] != "connectors" {
		t.Fatalf("missing = %q", missing)
	}
}
