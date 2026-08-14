package enginetest_test

import (
	"runtime"
	"testing"

	"github.com/tamnd/tomo/pkg/enginetest"
	"github.com/tamnd/tomo/pkg/harness"
	"github.com/tamnd/tomo/pkg/provider"
	"github.com/tamnd/tomo/pkg/sandbox"
)

// This is the whole argument for Phase 1. The five harness presets are driven
// through the same scripts as the five engines and compared against the same
// checked-in fixtures, so a preset that put one different byte on the wire fails
// here. Nothing in this file records anything new: it reads agent.json, cx.json,
// oi.json, kata.json and mini-<goos>.json, the files captured from the original
// engines in Phase 0, and asserts the replacement produces them.
//
// It never rewrites a golden. -update belongs to the engine test for as long as
// both exist, so a preset cannot quietly redefine the thing it is being measured
// against.
func TestGoldenHarnessPayload(t *testing.T) {
	if enginetest.UpdateGolden {
		t.Skip("goldens are captured from the engines, not the presets")
	}
	user := provider.UserText("Check the repo and tell me what it does.")

	t.Run("agent", func(t *testing.T) {
		rec := &enginetest.Recorder{Script: []*provider.Response{
			enginetest.ToolCall("call_1", "probe", `{"q":"layout"}`),
			enginetest.ToolCall("call_2", "probe", `{"q":"layout"}`),
			enginetest.Reply("It is a Go CLI."),
		}}
		e := harness.Agent(preset(rec))
		runHarness(t, "agent", e, rec, user)
	})

	t.Run("cx", func(t *testing.T) {
		rec := &enginetest.Recorder{Script: []*provider.Response{
			enginetest.ToolCall("call_1", "probe", `{"q":"layout"}`),
			enginetest.ToolCall("call_2", "touch", `{"path":"notes.md"}`),
			enginetest.Reply("Wrote the note."),
		}}
		e := harness.CX(preset(rec), false)
		runHarness(t, "cx", e, rec, user)
	})

	t.Run("oi", func(t *testing.T) {
		rec := &enginetest.Recorder{Script: []*provider.Response{
			enginetest.CodeBlock("Let me look.", "bash", "ls -1"),
			enginetest.Reply("It is a Go CLI."),
		}}
		e := harness.OI(preset(rec))
		runHarness(t, "oi", e, rec, user)
	})

	t.Run("kata", func(t *testing.T) {
		rec := &enginetest.Recorder{Script: []*provider.Response{
			enginetest.CodeBlock("Let me look.", "bash", "ls -1"),
			enginetest.Reply("It is a Go CLI."),
		}}
		e := harness.Kata(preset(rec))
		runHarness(t, "kata", e, rec, user)
	})

	t.Run("agent-compaction", func(t *testing.T) {
		rec := &enginetest.Recorder{Script: []*provider.Response{
			enginetest.ToolCall("call_1", "bulk", `{"n":"first"}`),
			enginetest.ToolCall("call_2", "bulk", `{"n":"second"}`),
			enginetest.ToolCall("call_3", "probe", `{"q":"layout"}`),
			enginetest.Reply("Read it all."),
		}}
		cfg := preset(rec)
		cfg.Compact = harness.Compaction(1, 64, 0)
		runHarness(t, "agent-compaction", harness.Agent(cfg), rec, user)
	})

	t.Run("cx-compaction", func(t *testing.T) {
		rec := &enginetest.Recorder{Script: []*provider.Response{
			enginetest.ToolCall("call_1", "bulk", `{"n":"first"}`),
			enginetest.ToolCall("call_2", "bulk", `{"n":"second"}`),
			enginetest.ToolCall("call_3", "probe", `{"q":"layout"}`),
			enginetest.Reply("Read it all."),
		}}
		cfg := preset(rec)
		cfg.Compact = harness.Compaction(1, 64, 0)
		runHarness(t, "cx-compaction", harness.CX(cfg, false), rec, user)
	})

	t.Run("mini", func(t *testing.T) {
		rec := &enginetest.Recorder{Script: []*provider.Response{
			enginetest.CodeBlock("Let me look.", "bash", "ls -1"),
			enginetest.CodeBlock("Done.", "bash", "echo COMPLETE_TASK_AND_SUBMIT_FINAL_OUTPUT"),
		}}
		e := harness.Mini(preset(rec))
		runHarness(t, "mini-"+runtime.GOOS, e, rec, user)
	})
}

// preset is the config every fixture runs under: the fixed clock and workspace
// the goldens were captured with, the synthetic toolset, and the stub sandbox
// that executes nothing.
func preset(rec *enginetest.Recorder) harness.Config {
	return harness.Config{
		Provider: rec,
		Model:    goldenModel,
		Run:      harness.Run{Now: goldenClock, Workspace: goldenWorkspace},
		Tools:    probeTools(),
		Box:      stubBox{},
	}
}

func runHarness(t *testing.T, name string, e *harness.Engine, rec *enginetest.Recorder, user provider.Message) {
	t.Helper()
	if _, err := e.Turn(t.Context(), nil, user, enginetest.Discard{}); err != nil {
		t.Fatalf("%s: turn: %v", name, err)
	}
	enginetest.Compare(t, name, enginetest.Record(name, "", rec))
}

// TestTokenFloorHarness holds the presets to the same floors the engines were
// held to. The floors are the point of the whole exercise: one loop is only an
// improvement if it did not cost anything to get there, and a system prompt or a
// tool schema that grew during the move is exactly the kind of regression that
// never gets noticed until the bill arrives.
func TestTokenFloorHarness(t *testing.T) {
	box, err := sandbox.New("none", goldenWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	reg := liveRegistry(box)

	floors := []enginetest.Floor{
		{Preset: "agent", System: 950, Tools: 1250, Total: 2150},
		{Preset: "cx", System: 1250, Tools: 1250, Total: 2450},
		{Preset: "oi", System: 600, Tools: 40, Total: 620},
		{Preset: "kata", System: 1220, Tools: 40, Total: 1240},
		{Preset: "mini", System: 160, Tools: 40, Total: 800},
	}

	for _, f := range floors {
		rec := &enginetest.Recorder{Script: []*provider.Response{enginetest.Reply("Hi.")}}
		cfg := harness.Config{
			Provider: rec,
			Model:    goldenModel,
			Run:      harness.Run{Now: goldenClock, Workspace: goldenWorkspace},
			Tools:    reg,
			Box:      stubBox{},
		}
		e, err := harness.New(f.Preset, cfg)
		if err != nil {
			t.Fatalf("%s: %v", f.Preset, err)
		}
		// The turn error is ignored on purpose. Only the first request is being
		// measured, and a preset that keeps going past it (mini answers a reply
		// with no bash block with a format error and asks again) runs off the end
		// of the one-reply script, which is not a failure of the thing under test.
		_, _ = e.Turn(t.Context(), nil, provider.UserText("Hi!"), enginetest.Discard{})
		if len(rec.Requests) == 0 {
			t.Fatalf("%s: made no model call", f.Preset)
		}
		c := enginetest.Measure(rec.Requests[0])
		t.Logf("%-6s system=%d tools=%d messages=%d total=%d", f.Preset, c.System, c.Tools, c.Messages, c.Total)
		for _, over := range f.Check(c) {
			t.Errorf("%s: %s", f.Preset, over)
		}
	}
}
