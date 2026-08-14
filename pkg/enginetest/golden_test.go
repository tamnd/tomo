package enginetest_test

import (
	"context"
	"encoding/json"
	"flag"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tamnd/tomo/pkg/agent"
	"github.com/tamnd/tomo/pkg/builtin"
	"github.com/tamnd/tomo/pkg/engine/cx"
	"github.com/tamnd/tomo/pkg/engine/kata"
	"github.com/tamnd/tomo/pkg/engine/mini"
	"github.com/tamnd/tomo/pkg/engine/oi"
	"github.com/tamnd/tomo/pkg/enginetest"
	"github.com/tamnd/tomo/pkg/provider"
	"github.com/tamnd/tomo/pkg/sandbox"
	"github.com/tamnd/tomo/pkg/tool"
)

func init() {
	flag.BoolVar(&enginetest.UpdateGolden, "update", false, "rewrite the golden files")
}

// The golden fixtures are pinned to fixed inputs so the only thing that can move
// them is a change to an engine. The clock is fixed because every prompt but
// mini's stamps the date, and the workspace is fixed because the builtin tool
// descriptions name it.
var (
	goldenClock     = time.Date(2026, 3, 14, 9, 26, 53, 0, time.UTC)
	goldenWorkspace = "/work"
	goldenModel     = "test/fixed-model"
)

// probeTools is the synthetic toolset the payload goldens run against. The real
// builtin set is what the floor test measures; here a small fixed set keeps the
// golden about how a loop assembles its messages instead of about which builtins
// happen to be registered, so a change to a builtin description does not churn
// five fixtures that are not testing it.
func probeTools() *tool.Registry {
	return tool.NewRegistry(
		tool.Tool{
			Name:        "probe",
			Description: "Return a fixed string. Exists only so a test can exercise a tool round trip.",
			Class:       tool.ClassRead,
			Schema:      []byte(`{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}`),
			Run: func(ctx context.Context, in json.RawMessage) (string, error) {
				return "probe ok", nil
			},
		},
		tool.Tool{
			Name:        "bulk",
			Description: "Return a large fixed string. Exists only so a test can push a result past the compaction threshold.",
			Class:       tool.ClassRead,
			Schema:      []byte(`{"type":"object","properties":{"n":{"type":"string"}},"required":["n"]}`),
			Run: func(ctx context.Context, in json.RawMessage) (string, error) {
				return strings.Repeat("bulk output line\n", 64), nil
			},
		},
		tool.Tool{
			Name:        "touch",
			Description: "Pretend to write a file. Exists only so a test can trip the write-class governors.",
			Class:       tool.ClassWrite,
			Schema:      []byte(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
			Run: func(ctx context.Context, in json.RawMessage) (string, error) {
				return "touched", nil
			},
		},
	)
}

// stubBox stands in for the sandbox in the code-block engines. It executes
// nothing, so a fixture does not depend on what is installed on the machine
// running the test. The one thing it does interpret is an echo of mini's submit
// marker, since that is how mini's loop is told the run is over and a stub that
// swallowed it would leave the loop with no way to stop.
type stubBox struct{}

func (stubBox) Name() string { return "stub" }
func (stubBox) Run(ctx context.Context, argv []string) (string, error) {
	for _, a := range argv {
		if strings.Contains(a, submitMarker) {
			return submitMarker + "\ndone\n", nil
		}
	}
	return "stub output\n", nil
}

// submitMarker is mini's finish signal, spelled out here rather than imported
// because the engine keeps it unexported.
const submitMarker = "COMPLETE_TASK_AND_SUBMIT_FINAL_OUTPUT"

// TestGoldenPayload is the load-bearing test of the harness migration. It drives
// every engine through the same scripted conversation and compares what each one
// put on the wire against a checked-in fixture. Two engines that produce
// byte-identical requests are indistinguishable to a model, which is a stronger
// claim than any set of behavioural assertions and is what makes it safe to
// replace five loops with one.
func TestGoldenPayload(t *testing.T) {
	user := provider.UserText("Check the repo and tell me what it does.")

	t.Run("agent", func(t *testing.T) {
		e := &agent.Agent{
			Model:     goldenModel,
			System:    agent.SystemPrompt(goldenClock, goldenWorkspace, "", "", ""),
			Tools:     probeTools(),
			Workspace: goldenWorkspace,
		}
		rec := &enginetest.Recorder{Script: []*provider.Response{
			enginetest.ToolCall("call_1", "probe", `{"q":"layout"}`),
			enginetest.ToolCall("call_2", "probe", `{"q":"layout"}`),
			enginetest.Reply("It is a Go CLI."),
		}}
		e.Provider = rec
		run(t, "agent", "tool call, a repeat that feeds the stall counter, then a plain finish", e, rec, user)
	})

	t.Run("cx", func(t *testing.T) {
		e := &cx.Engine{
			Model:     goldenModel,
			System:    cx.SystemPrompt(goldenClock, goldenWorkspace, "", "", "", false),
			Tools:     probeTools(),
			Workspace: goldenWorkspace,
		}
		rec := &enginetest.Recorder{Script: []*provider.Response{
			enginetest.ToolCall("call_1", "probe", `{"q":"layout"}`),
			enginetest.ToolCall("call_2", "touch", `{"path":"notes.md"}`),
			enginetest.Reply("Wrote the note."),
		}}
		e.Provider = rec
		run(t, "cx", "read, write, finish", e, rec, user)
	})

	t.Run("oi", func(t *testing.T) {
		e := &oi.Engine{
			Model:     goldenModel,
			System:    oi.SystemPrompt(goldenClock, goldenWorkspace, "", "", ""),
			Box:       stubBox{},
			Workspace: goldenWorkspace,
		}
		rec := &enginetest.Recorder{Script: []*provider.Response{
			enginetest.CodeBlock("Let me look.", "bash", "ls -1"),
			enginetest.Reply("It is a Go CLI."),
		}}
		e.Provider = rec
		run(t, "oi", "one fenced block, then a reply with no block", e, rec, user)
	})

	t.Run("kata", func(t *testing.T) {
		e := &kata.Engine{
			Model:     goldenModel,
			System:    kata.SystemPrompt(goldenClock, goldenWorkspace, "", "", ""),
			Box:       stubBox{},
			Workspace: goldenWorkspace,
		}
		rec := &enginetest.Recorder{Script: []*provider.Response{
			enginetest.CodeBlock("Let me look.", "bash", "ls -1"),
			enginetest.Reply("It is a Go CLI."),
		}}
		e.Provider = rec
		run(t, "kata", "one fenced block, then a reply with no block", e, rec, user)
	})

	// Compaction only has a subject in the two engines that carry tool results
	// in the payload. It is the one part of a turn that rewrites history the
	// model has already seen, so what the stub says and where it lands are worth
	// a fixture of their own. The tail and the threshold are pushed down so three
	// rounds are enough to trip it; the defaults would need a transcript nobody
	// wants to read in a diff.
	t.Run("agent-compaction", func(t *testing.T) {
		e := &agent.Agent{
			Model:           goldenModel,
			System:          agent.SystemPrompt(goldenClock, goldenWorkspace, "", "", ""),
			Tools:           probeTools(),
			Workspace:       goldenWorkspace,
			CompactTail:     1,
			CompactMinBytes: 64,
		}
		rec := &enginetest.Recorder{Script: []*provider.Response{
			enginetest.ToolCall("call_1", "bulk", `{"n":"first"}`),
			enginetest.ToolCall("call_2", "bulk", `{"n":"second"}`),
			enginetest.ToolCall("call_3", "probe", `{"q":"layout"}`),
			enginetest.Reply("Read it all."),
		}}
		e.Provider = rec
		run(t, "agent-compaction", "two large results, the older one elided once it falls out of the tail window", e, rec, user)
	})

	t.Run("cx-compaction", func(t *testing.T) {
		e := &cx.Engine{
			Model:           goldenModel,
			System:          cx.SystemPrompt(goldenClock, goldenWorkspace, "", "", "", false),
			Tools:           probeTools(),
			Workspace:       goldenWorkspace,
			CompactTail:     1,
			CompactMinBytes: 64,
		}
		rec := &enginetest.Recorder{Script: []*provider.Response{
			enginetest.ToolCall("call_1", "bulk", `{"n":"first"}`),
			enginetest.ToolCall("call_2", "bulk", `{"n":"second"}`),
			enginetest.ToolCall("call_3", "probe", `{"q":"layout"}`),
			enginetest.Reply("Read it all."),
		}}
		e.Provider = rec
		run(t, "cx-compaction", "two large results, the older one elided once it falls out of the tail window", e, rec, user)
	})

	// mini is the one engine whose payload depends on the host: it puts the
	// machine's uname in the task message and adds a macOS section to it when it
	// is running on a Mac. The uname comes back through the sandbox and the stub
	// answers it the same way everywhere, but the macOS section is read straight
	// off runtime.GOOS with no seam to pin it, so this fixture is per platform.
	// Each one is checked on the platform it was recorded on, which is the honest
	// version of a fixture that cannot be made host independent without changing
	// the engine.
	t.Run("mini", func(t *testing.T) {
		e := &mini.Engine{
			Model:     goldenModel,
			System:    mini.SystemPrompt(),
			Box:       stubBox{},
			Workspace: goldenWorkspace,
		}
		rec := &enginetest.Recorder{Script: []*provider.Response{
			enginetest.CodeBlock("Let me look.", "bash", "ls -1"),
			enginetest.CodeBlock("Done.", "bash", "echo COMPLETE_TASK_AND_SUBMIT_FINAL_OUTPUT"),
		}}
		e.Provider = rec
		run(t, "mini-"+runtime.GOOS, "one command, then the submit marker", e, rec, user)
	})
}

func run(t *testing.T, name, note string, e enginetest.Engine, rec *enginetest.Recorder, user provider.Message) {
	t.Helper()
	if _, err := e.Turn(t.Context(), nil, user, enginetest.Discard{}); err != nil {
		t.Fatalf("%s: turn: %v", name, err)
	}
	enginetest.Compare(t, name, enginetest.Record(name, note, rec))
}

// TestTokenFloor is the ratchet. tomo's published 00-hello figure is 1,660
// tokens against claude-code's 20,327, and that number is a product of a small
// system prompt and a narrow tool schema. Both are easy to inflate by accident
// and nearly impossible to deflate later, so the cost of a first request is a
// checked-in literal and raising one is a deliberate edit.
//
// The floors are estimates from a four-bytes-per-token rule, not provider
// accounting. They are set close enough to bite on a real regression and loose
// enough not to fire on a one-word wording change.
func TestTokenFloor(t *testing.T) {
	box, err := sandbox.New("none", goldenWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	reg := liveRegistry(box)

	// Measured, then rounded up by roughly a tenth. That headroom absorbs a
	// reworded sentence without absorbing a new tool or a new prompt section.
	// The three code-block engines pass no tools at all and their floor of 40 is
	// there to catch a toolset appearing, not to bound one.
	floors := []enginetest.Floor{
		{Preset: "agent", System: 950, Tools: 1250, Total: 2150},
		{Preset: "cx", System: 1250, Tools: 1250, Total: 2450},
		{Preset: "oi", System: 600, Tools: 40, Total: 620},
		{Preset: "kata", System: 1220, Tools: 40, Total: 1240},
		{Preset: "mini", System: 160, Tools: 40, Total: 800},
	}

	firsts := map[string]provider.Request{
		"agent": first(t, &agent.Agent{
			Model:  goldenModel,
			System: agent.SystemPrompt(goldenClock, goldenWorkspace, "", "", ""),
			Tools:  reg, Workspace: goldenWorkspace,
		}),
		"cx": first(t, &cx.Engine{
			Model:  goldenModel,
			System: cx.SystemPrompt(goldenClock, goldenWorkspace, "", "", "", false),
			Tools:  reg, Workspace: goldenWorkspace,
		}),
		"oi": first(t, &oi.Engine{
			Model:  goldenModel,
			System: oi.SystemPrompt(goldenClock, goldenWorkspace, "", "", ""),
			Box:    stubBox{}, Workspace: goldenWorkspace,
		}),
		"kata": first(t, &kata.Engine{
			Model:  goldenModel,
			System: kata.SystemPrompt(goldenClock, goldenWorkspace, "", "", ""),
			Box:    stubBox{}, Workspace: goldenWorkspace,
		}),
		"mini": first(t, &mini.Engine{
			Model:  goldenModel,
			System: mini.SystemPrompt(),
			Box:    stubBox{}, Workspace: goldenWorkspace,
		}),
	}

	for _, f := range floors {
		req, ok := firsts[f.Preset]
		if !ok {
			t.Fatalf("no first request captured for %s", f.Preset)
		}
		c := enginetest.Measure(req)
		t.Logf("%-6s system=%d tools=%d messages=%d total=%d", f.Preset, c.System, c.Tools, c.Messages, c.Total)
		for _, over := range f.Check(c) {
			t.Errorf("%s: %s", f.Preset, over)
		}
	}
}

// liveRegistry builds the toolset a real turn sees. It mirrors the filtering in
// cli.resolveParts: the time tool is dropped because the system prompt already
// carries the clock, and the whole point of the floor is to measure what a turn
// actually pays for.
func liveRegistry(box sandbox.Sandbox) *tool.Registry {
	reg := tool.NewRegistry()
	for _, t := range builtin.All(box, goldenWorkspace) {
		if t.Name == "time" {
			continue
		}
		reg.Add(t)
	}
	return reg
}

// first runs a turn and returns the request the engine built before it had seen
// anything from the model, which is what 00-hello measures.
//
// The turn error is deliberately ignored. A plain reply ends the turn for most
// of the engines, but mini keeps going until a command prints its submit marker,
// so it asks for a second call and runs off the end of the one-reply script.
// That is fine here: the request under measurement was already recorded, and
// scripting each engine to a clean finish would tie this test to loop behaviour
// the golden test already covers.
func first(t *testing.T, e enginetest.Engine) provider.Request {
	t.Helper()
	rec := &enginetest.Recorder{Script: []*provider.Response{enginetest.Reply("Hi.")}}
	bind(e, rec)
	_, _ = e.Turn(t.Context(), nil, provider.UserText("Hi!"), enginetest.Discard{})
	if len(rec.Requests) == 0 {
		t.Fatal("engine made no model call")
	}
	return rec.Requests[0]
}

// bind sets the recorder as the engine's provider. Every engine has the field
// but they are five unrelated structs, so this is a switch rather than an
// interface. Phase 1 deletes it along with four of the five cases.
func bind(e enginetest.Engine, rec *enginetest.Recorder) {
	switch v := e.(type) {
	case *agent.Agent:
		v.Provider = rec
	case *cx.Engine:
		v.Provider = rec
	case *oi.Engine:
		v.Provider = rec
	case *kata.Engine:
		v.Provider = rec
	case *mini.Engine:
		v.Provider = rec
	}
}
