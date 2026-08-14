package cli

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/tamnd/tomo/pkg/agent"
	"github.com/tamnd/tomo/pkg/config"
	"github.com/tamnd/tomo/pkg/harness"
	"github.com/tamnd/tomo/pkg/tool"
)

// TOMO_HARNESS=1 routes a run through pkg/harness instead of the five engine
// packages. It is here so the new loop can be measured against the old one on
// real work before anything is deleted: same command, same flags, same
// benchmark, one environment variable apart. Phase 1 PR 2 makes the harness the
// only path and this switch goes away with it.
//
// The presets are proved byte-identical to the engines by the golden payload
// test, so on a build with no engine-specific knob set the two arms should score
// the same. That is what the labs run checks.
func harnessSelected() bool { return os.Getenv("TOMO_HARNESS") == "1" }

// buildHarnessLoop is buildLoop's harness twin. It resolves the same parts, so a
// harness run reads the same memory, the same skills and the same toolset, and
// differs only in which loop drives them.
func buildHarnessLoop(cfg *config.Config, b agentBuild, guard agent.Gate, extra ...tool.Tool) (engine, string, error) {
	name := b.engine
	if name == "" {
		name = "agent"
	}
	if err := harnessUnsupported(name); err != nil {
		return nil, "", err
	}
	parts, err := resolveParts(cfg, b, extra...)
	if err != nil {
		return nil, "", err
	}

	c := compactFromEnv()
	hc := harness.Config{
		Provider: parts.provider,
		Model:    parts.modelID,
		Run: harness.Run{
			Now:         time.Now(),
			Workspace:   parts.workspace,
			Persona:     b.persona,
			MemoryIndex: parts.index,
			SkillsIndex: parts.skillIndex,
		},
		Tools:    parts.reg,
		Box:      parts.box,
		Gate:     guard,
		Sections: harnessSections(),
		Compact:  harness.Compaction(c.tail, c.minBytes, c.budgetTokens),
		Template: os.Getenv("TOMO_MINI_TEMPLATE"),
	}
	// TOMO_MAX_ROUNDS bounds the loop at a round boundary. Zero keeps it
	// unbounded, which is the normal mode. TOMO_MINI_MAX_STEPS is mini's spelling
	// of the same bound, kept so an existing mini arm runs unchanged.
	if v, err := strconv.Atoi(os.Getenv("TOMO_MAX_ROUNDS")); err == nil {
		hc.MaxRounds = v
	}
	if v, err := strconv.Atoi(os.Getenv("TOMO_MINI_MAX_STEPS")); err == nil && name == "mini" {
		hc.MaxRounds = v
	}
	// TOMO_MINI_TIMEOUT is the per-command kill limit in seconds.
	if v, err := strconv.Atoi(os.Getenv("TOMO_MINI_TIMEOUT")); err == nil && v > 0 {
		hc.Timeout = time.Duration(v) * time.Second
	}

	e, err := harness.New(name, hc)
	if err != nil {
		return nil, "", err
	}
	label := parts.label
	if name != "agent" {
		label += " · " + name
	}
	return e, label + " · harness", nil
}

// harnessSections turns the four prompt knobs into sections, in the order the
// call site used to concatenate them so an arm that arms two gets the same
// prompt it always did.
func harnessSections() []harness.Section {
	var out []harness.Section
	if os.Getenv("TOMO_OI_VERIFY") == "1" {
		out = append(out, harness.Verify())
	}
	// TOMO_OI_REPRO and TOMO_OI_SCOPE are not read here. Each arms a gate as well
	// as appending its directive, and the gates are not carried yet, so those
	// runs are refused below rather than half honoured.
	if os.Getenv("TOMO_OI_FOCUS") == "1" {
		out = append(out, harness.Focus())
	}
	return out
}

// harnessUnsupported refuses a run whose knobs the harness does not implement
// yet. The oi engine grew six opt-in gates that live above the turn loop (an
// executing-check gate, a reproduction gate, an issue-example pass, a
// test-authoring pass, a regression guard, a checklist decomposer), and they are
// Phase 3 work, not Phase 1. Silently ignoring one would make a benchmark arm
// report a number for a configuration it never ran, which is worse than not
// running it, so this fails loudly with the knob named.
func harnessUnsupported(name string) error {
	knobs := []struct {
		env  string
		what string
	}{
		{"TOMO_OI_GATE", "the executing-check gate"},
		{"TOMO_OI_REPRO", "the reproduction gate"},
		{"TOMO_OI_SCOPE", "the scope lever's executing-check gate"},
		{"TOMO_OI_EXAMPLES", "the issue-example pass"},
		{"TOMO_OI_TESTGEN", "the test-authoring pass"},
		{"TOMO_OI_REGRESS", "the regression guard"},
		{"TOMO_OI_DECOMPOSE", "the checklist decomposer"},
	}
	for _, k := range knobs {
		if os.Getenv(k.env) == "1" {
			return fmt.Errorf("TOMO_HARNESS=1 does not carry %s yet (%s=1); run it on the %s engine or unset the knob", k.what, k.env, name)
		}
	}
	return nil
}
