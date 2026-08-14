package harness_test

import (
	"strings"
	"testing"

	"github.com/tamnd/tomo/pkg/harness"
	"github.com/tamnd/tomo/pkg/tool"
)

// The governor tables are the part of a preset that is hardest to read out of a
// golden, because a table only shows up in a payload once something fires. This
// pins them by name and in order, so a reordering or a dropped governor is a
// test failure with the table printed rather than a behaviour change nobody
// notices until a long run goes wrong.
//
// Order matters on the finish path: the first objection wins the round, so
// moving verify-green above clean-tree would change which nudge a stuck turn
// gets. It does not matter on the round path, where every governor is asked, but
// keeping one list keeps the tables comparable side by side.
func TestGovernorTables(t *testing.T) {
	cfg := harness.Config{Model: "test/fixed-model", Tools: tool.NewRegistry()}
	want := map[string][]string{
		"agent": {"stall", "no-edit", "churn", "sprawl", "truncation", "test-guard", "verify-green"},
		"cx":    {"stall", "no-edit", "churn", "sprawl", "truncation", "test-guard", "verify-green"},
		"oi":    {"stall", "no-edit", "churn", "sprawl", "converged", "truncation", "dropped-block", "clean-tree", "verify-green"},
		"kata":  {"stall", "no-edit", "churn", "sprawl", "rounds", "truncation", "dropped-block", "clean-tree", "reproduce-first", "verify-green"},
		"mini":  {"format"},
	}
	for name, exp := range want {
		e, err := harness.New(name, cfg)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var got []string
		for _, g := range e.Governors() {
			got = append(got, g.Name())
		}
		if strings.Join(got, ",") != strings.Join(exp, ",") {
			t.Errorf("%s governors\n  got:  %s\n  want: %s", name, strings.Join(got, ", "), strings.Join(exp, ", "))
		}
	}
}

// A governor carries per-turn state, so the table has to be built fresh for each
// turn. Handing the loop one shared slice would let a nudge that fired in turn
// one stay fired for the rest of the session, which is the kind of bug that only
// shows up on the second task of a long chat.
func TestGovernorsAreFreshPerTurn(t *testing.T) {
	e, err := harness.New("agent", harness.Config{Tools: tool.NewRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	a, b := e.Governors(), e.Governors()
	if len(a) == 0 || len(a) != len(b) {
		t.Fatalf("governor tables differ in length: %d and %d", len(a), len(b))
	}
	if a[0] == b[0] {
		t.Error("two calls returned the same governor value, so per-turn state is shared between turns")
	}
}

// The surfaces are the first seam, and which one a preset picks is the single
// biggest thing about it: a structured schema on every request, or none at all
// and a fence the engine executes.
func TestPresetSurfaces(t *testing.T) {
	cfg := harness.Config{Model: "test/fixed-model", Tools: tool.NewRegistry()}
	want := map[string]string{
		"agent": "toolcall",
		"cx":    "toolcall",
		"oi":    "codeblock/dialect",
		"kata":  "codeblock/dialect",
		"mini":  "codeblock/bash",
	}
	for name, exp := range want {
		e, err := harness.New(name, cfg)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := e.Surface.Name(); got != exp {
			t.Errorf("%s surface is %s, want %s", name, got, exp)
		}
	}
}

// An unknown engine name is an error, not a quiet fallback to the default. A
// typo in a config or a benchmark arm that silently ran a different loop is the
// worst possible failure for a measurement.
func TestUnknownPreset(t *testing.T) {
	if _, err := harness.New("codex", harness.Config{}); err == nil {
		t.Fatal("an unknown engine name was accepted")
	}
	if _, err := harness.New("", harness.Config{Tools: tool.NewRegistry()}); err != nil {
		t.Fatalf("the empty name should build the default preset: %v", err)
	}
}
