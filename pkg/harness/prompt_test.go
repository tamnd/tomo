package harness_test

import (
	"testing"
	"time"

	"github.com/tamnd/tomo/pkg/agent"
	"github.com/tamnd/tomo/pkg/engine/cx"
	"github.com/tamnd/tomo/pkg/engine/kata"
	"github.com/tamnd/tomo/pkg/engine/mini"
	"github.com/tamnd/tomo/pkg/engine/oi"
	"github.com/tamnd/tomo/pkg/harness"
)

// The prompt Markdown is copied into pkg/harness because go:embed cannot reach
// outside its own directory, so for one release there are two copies of each
// brief. This is what keeps them honest: every preset's assembled prompt is
// compared byte for byte against the engine builder it replaces, so a copy that
// drifts fails here rather than quietly changing what a model is told. The test
// goes away with the engine packages.
func TestPromptParity(t *testing.T) {
	now := time.Date(2026, 3, 14, 9, 26, 53, 0, time.UTC)
	run := harness.Run{
		Now:         now,
		Workspace:   "/work",
		Persona:     "  a specialist worker  ",
		MemoryIndex: "- one topic",
		SkillsIndex: "- one skill",
	}
	cfg := harness.Config{Model: "test/fixed-model", Run: run}

	cases := []struct {
		name string
		got  string
		want string
	}{
		{"agent", harness.Agent(cfg).System, agent.SystemPrompt(now, run.Workspace, run.Persona, run.MemoryIndex, run.SkillsIndex)},
		{"cx", harness.CX(cfg, false).System, cx.SystemPrompt(now, run.Workspace, run.Persona, run.MemoryIndex, run.SkillsIndex, false)},
		{"cx-offline", harness.CX(cfg, true).System, cx.SystemPrompt(now, run.Workspace, run.Persona, run.MemoryIndex, run.SkillsIndex, true)},
		{"oi", harness.OI(cfg).System, oi.SystemPrompt(now, run.Workspace, run.Persona, run.MemoryIndex, run.SkillsIndex)},
		{"kata", harness.Kata(cfg).System, kata.SystemPrompt(now, run.Workspace, run.Persona, run.MemoryIndex, run.SkillsIndex)},
		{"mini", harness.Mini(cfg).System, mini.SystemPrompt()},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: assembled prompt differs from the engine builder\n--- harness ---\n%s\n--- engine ---\n%s", c.name, c.got, c.want)
		}
	}
}

// The four optional directives were appended to the system string at the call
// site with a blank line between them. They are sections now, and a section join
// has to produce the same bytes, otherwise every A/B arm that armed one is
// comparing against a prompt that no longer exists.
func TestDirectiveParity(t *testing.T) {
	now := time.Date(2026, 3, 14, 9, 26, 53, 0, time.UTC)
	run := harness.Run{Now: now, Workspace: "/work"}
	base := oi.SystemPrompt(now, run.Workspace, "", "", "")

	cases := []struct {
		name    string
		section harness.Section
		want    string
	}{
		{"verify", harness.Verify(), base + "\n\n" + oi.VerifyDirective},
		{"repro", harness.Repro(), base + "\n\n" + oi.ReproDirective},
		{"scope", harness.Scope(), base + "\n\n" + oi.ScopeDirective},
		{"focus", harness.Focus(), base + "\n\n" + oi.FocusDirective},
	}
	for _, c := range cases {
		got := harness.OI(harness.Config{Run: run, Sections: []harness.Section{c.section}}).System
		if got != c.want {
			t.Errorf("%s: assembled prompt differs from the concatenated one", c.name)
		}
	}
}

// Arming more than one directive has to stack them in table order with the same
// separator, since that is what the call site did when two knobs were set at
// once.
func TestDirectiveStacking(t *testing.T) {
	now := time.Date(2026, 3, 14, 9, 26, 53, 0, time.UTC)
	run := harness.Run{Now: now, Workspace: "/work"}
	want := oi.SystemPrompt(now, run.Workspace, "", "", "") + "\n\n" + oi.ScopeDirective + "\n\n" + oi.FocusDirective
	got := harness.OI(harness.Config{Run: run, Sections: []harness.Section{harness.Scope(), harness.Focus()}}).System
	if got != want {
		t.Errorf("stacked directives differ from the concatenated ones\n--- harness ---\n%s\n--- concatenated ---\n%s", got, want)
	}
}
