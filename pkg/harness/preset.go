package harness

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/tamnd/tomo/pkg/agent"
	"github.com/tamnd/tomo/pkg/provider"
	"github.com/tamnd/tomo/pkg/sandbox"
	"github.com/tamnd/tomo/pkg/tool"
)

// The presets. An engine used to be a package; here it is a constructor that
// says which component fills each of the four seams, and every line of it is
// configuration rather than mechanism. The five are exactly the five tomo had,
// with the same prompts, the same thresholds and the same nudge wording, because
// a refactor that also changed behaviour would be untestable.
//
// Read them side by side and the shape of the design shows: agent and cx differ
// only in a brief and a toolset, oi and kata differ in three governors, and mini
// differs in its grammar and its runner. That is what was buried in five
// packages.

// Config is what a preset needs to build an engine. The zero value is not
// usable: a provider, a model and a workspace are always required, and a
// tool-call preset also needs a registry.
type Config struct {
	Provider provider.Provider
	Model    string
	// Run carries the workspace and the other facts the prompt names.
	Run Run
	// Tools is the registry the tool-call presets hand the model. The code-block
	// presets ignore it: their model gets no schema at all.
	Tools *tool.Registry
	// Box is the sandbox the code-block presets execute through. A nil box runs
	// unconfined, which is what sandbox mode "none" means.
	Box sandbox.Sandbox
	// Gate is the policy check every action passes. Nil allows everything, which
	// is only appropriate for a test.
	Gate agent.Gate
	// Sections are appended to the preset's brief, which is how the optional
	// directives are opted into.
	Sections []Section
	// Compact is the history projection. Nil sends the transcript whole.
	Compact Projector
	// MaxRounds bounds the model calls in one turn. Zero is unbounded.
	MaxRounds int
	// Template picks mini's instance template, "" being the generic brief and
	// "swebench" the issue-fixing one. Ignored by every other preset.
	Template string
	// Timeout is mini's per-command kill limit. Zero is the preset's own.
	Timeout time.Duration
}

// New builds the preset by name, which is the string the CLI's engine flag
// carries. An unknown name is an error rather than a silent fallback, so a typo
// in a config does not quietly run a different loop.
func New(name string, cfg Config) (*Engine, error) {
	switch name {
	case "", "agent":
		return Agent(cfg), nil
	case "cx":
		return CX(cfg, false), nil
	case "cx-offline":
		return CX(cfg, true), nil
	case "oi":
		return OI(cfg), nil
	case "kata":
		return Kata(cfg), nil
	case "mini":
		return Mini(cfg), nil
	default:
		return nil, fmt.Errorf("unknown engine: %s", name)
	}
}

// Agent is tomo's default preset: structured tool calls, tomo's own brief, the
// four convergence signals, and the two finish guards that keep a coding turn
// from ending on a weakened test or a red check.
func Agent(cfg Config) *Engine {
	return &Engine{
		Provider:  cfg.Provider,
		Model:     cfg.Model,
		System:    Prompt{Name: "agent", Sections: []Section{Brief("agent")}}.With(cfg.Sections...).Render(cfg.Run),
		Surface:   &ToolCall{Registry: cfg.Tools, Verify: verifier(VerifyMarkers)},
		Governors: callGovernors,
		Projector: cfg.Compact,
		Gate:      cfg.Gate,
		Workspace: cfg.Run.Workspace,
		MaxRounds: cfg.MaxRounds,
	}
}

// CX is the codex-shaped preset: the same surface and governors as the default,
// a brief that leans on wide grounding, one root-cause fix and verify before
// done, and an offline variant that forbids reaching the answer from outside the
// checked-out tree. The two engines were always one loop with two prompts, which
// is why this is one constructor with a flag.
func CX(cfg Config, offline bool) *Engine {
	brief := "cx"
	if offline {
		brief = "cx-offline"
	}
	return &Engine{
		Provider:  cfg.Provider,
		Model:     cfg.Model,
		System:    Prompt{Name: brief, Sections: []Section{Brief(brief)}}.With(cfg.Sections...).Render(cfg.Run),
		Surface:   &ToolCall{Registry: cfg.Tools, Verify: verifier(VerifyMarkers)},
		Governors: callGovernors,
		Projector: cfg.Compact,
		Gate:      cfg.Gate,
		Workspace: cfg.Run.Workspace,
		MaxRounds: cfg.MaxRounds,
	}
}

// callGovernors is the table the two tool-call presets share. Round: the four
// convergence signals. Finish: recover a truncated reply, then refuse an ending
// that weakened a test or left a red check behind.
func callGovernors() []Governor {
	return []Governor{
		&Pace{named: "stall", Read: readStall, NudgeAt: stallNudgeAt, Limit: stallLimit, Text: callStallText},
		&Pace{named: "no-edit", Read: readSinceEdit, NudgeAt: noEditNudgeAt, Limit: noEditLimit, Text: callNoEditText},
		&Pace{named: "churn", Read: readWrites, NudgeAt: churnNudgeAt, Limit: churnLimit, Text: callChurnText},
		&Pace{named: "sprawl", Read: readFiles, NudgeAt: sprawlNudgeAt, Text: callSprawlText},
		&Truncation{named: "truncation", Text: callTruncationText, Cap: truncationCap, HaltAtCap: true},
		&TestGuard{named: "test-guard", Text: testWeakenedText},
		&VerifyGreen{named: "verify-green", Text: callVerifyGreenText},
	}
}

// OI is the Open Interpreter preset: one exec primitive reached by writing a
// fenced block, a brief that asks for small informed steps off real output, and
// the salvage path for a model that answers a no-tools request with a tool call
// anyway. Its convergence table is the tool-call four reworded for a surface
// whose edits are observed through git, plus the round-level stop once a round
// has both changed the tree and ended green.
func OI(cfg Config) *Engine {
	grammar := Dialect
	grammar.Salvage = salvageToolBlocks
	return &Engine{
		Provider: cfg.Provider,
		Model:    cfg.Model,
		System:   Prompt{Name: "oi", Sections: []Section{Brief("oi")}}.With(cfg.Sections...).Render(cfg.Run),
		Surface: &CodeBlock{
			Model:   cfg.Model,
			Grammar: grammar,
			Runner:  &Sandboxed{Box: cfg.Box, Workspace: cfg.Run.Workspace},
			Verify:  verifier(CodeVerifyMarkers),
		},
		Governors: oiGovernors,
		Projector: cfg.Compact,
		Gate:      cfg.Gate,
		Workspace: cfg.Run.Workspace,
		Watch:     Worktree(cfg.Box, cfg.Run.Workspace),
		MaxRounds: cfg.MaxRounds,
	}
}

// oiGovernors is oi's table. The truncation governor does not halt at its cap
// here: a truncated reply falls through to the rest of the finish table, so a
// model that ran out of output and also left a clean tree still gets told to
// write the fix. The clean-tree guard fires twice, the second time with the
// wording that removes the offline excuse.
func oiGovernors() []Governor {
	return []Governor{
		&Pace{named: "stall", Read: readStall, NudgeAt: stallNudgeAt, Limit: stallLimit, Text: codeStallText},
		&Pace{named: "no-edit", Read: readSinceEdit, NudgeAt: noEditNudgeAt, Limit: noEditLimit, Text: codeNoEditText},
		&Pace{named: "churn", Read: readWrites, NudgeAt: churnNudgeAt, Limit: churnLimit, Text: codeChurnText},
		&Pace{named: "sprawl", Read: readFiles, NudgeAt: sprawlNudgeAt, Text: codeSprawlText},
		&Converged{named: "converged"},
		&Truncation{named: "truncation", Text: codeTruncationText, Cap: truncationCap},
		&DroppedBlock{named: "dropped-block", Text: codeDroppedBlockText, Runnable: runnableTag},
		&CleanTree{named: "clean-tree", Text: codeNoEditFinishText, Hallucinated: codeHallucinatedText, Persist: codePersistText, Cap: cleanTreeCap},
		&VerifyGreen{named: "verify-green", Text: codeVerifyGreenText},
	}
}

// Kata is the code-as-action preset with the two disciplines kata added on top
// of oi: reproduce the reported failure before calling a fix done, and treat
// rounds as a budget so a run whose every round looks productive still
// converges. It does not salvage a stray tool call and it stops the clean-tree
// guard at one firing, both deliberate differences from oi.
func Kata(cfg Config) *Engine {
	return &Engine{
		Provider: cfg.Provider,
		Model:    cfg.Model,
		System:   Prompt{Name: "kata", Sections: []Section{Brief("kata")}}.With(cfg.Sections...).Render(cfg.Run),
		Surface: &CodeBlock{
			Model:   cfg.Model,
			Grammar: Dialect,
			Runner:  &Sandboxed{Box: cfg.Box, Workspace: cfg.Run.Workspace},
			Verify:  verifier(CodeVerifyMarkers),
		},
		Governors: kataGovernors,
		Projector: cfg.Compact,
		Gate:      cfg.Gate,
		Workspace: cfg.Run.Workspace,
		Watch:     Worktree(cfg.Box, cfg.Run.Workspace),
		MaxRounds: cfg.MaxRounds,
	}
}

// kataGovernors is oi's table plus the whole-turn round budget and the
// reproduce-first guard, minus the round-level green stop and oi's second
// clean-tree firing.
func kataGovernors() []Governor {
	return []Governor{
		&Pace{named: "stall", Read: readStall, NudgeAt: stallNudgeAt, Limit: stallLimit, Text: codeStallText},
		&Pace{named: "no-edit", Read: readSinceEdit, NudgeAt: noEditNudgeAt, Limit: noEditLimit, Text: codeNoEditText},
		&Pace{named: "churn", Read: readWrites, NudgeAt: churnNudgeAt, Limit: churnLimit, Text: codeChurnText},
		&Pace{named: "sprawl", Read: readFiles, NudgeAt: sprawlNudgeAt, Text: codeSprawlText},
		&Pace{named: "rounds", Read: readRounds, NudgeAt: roundNudgeAt, Limit: roundLimit, Text: codeRoundsText},
		&Truncation{named: "truncation", Text: codeTruncationText, Cap: truncationCap},
		&DroppedBlock{named: "dropped-block", Text: codeDroppedBlockText, Runnable: runnableTag},
		&CleanTree{named: "clean-tree", Text: codeNoEditFinishText, Hallucinated: codeHallucinatedText, Cap: 1},
		&ReproduceFirst{named: "reproduce-first", Text: codeReproduceText},
		&VerifyGreen{named: "verify-green", Text: codeVerifyGreenText},
	}
}

// Mini is the mini-swe-agent port, and it is the preset that proves the seams
// are real: a different grammar (exactly one bash fence), a different runner (a
// fresh subshell, output shaped mini's way), a different first message (the task
// in mini's instance template), a static system prompt, and one governor. None
// of that needed a new loop.
func Mini(cfg Config) *Engine {
	runner := &Bash{Box: cfg.Box, Workspace: cfg.Run.Workspace, Timeout: cfg.Timeout}
	return &Engine{
		Provider: cfg.Provider,
		Model:    cfg.Model,
		System:   Prompt{Name: "mini", Sections: []Section{MiniBrief()}}.With(cfg.Sections...).Render(cfg.Run),
		Surface: &CodeBlock{
			Model:   cfg.Model,
			Grammar: BashFence,
			Runner:  runner,
			Wrap:    miniWrap(runner, cfg.Template, cfg.Run.Workspace),
		},
		Governors: miniGovernors,
		Projector: cfg.Compact,
		Gate:      cfg.Gate,
		Workspace: cfg.Run.Workspace,
		MaxRounds: cfg.MaxRounds,
	}
}

// miniGovernors is one governor. mini has no convergence table by design: the
// model ends its own run with the submit marker, and the only thing the harness
// insists on is that a reply carries exactly one action. Nothing watches the
// worktree either, which is why the mini preset sets no Watch.
func miniGovernors() []Governor {
	return []Governor{&Format{named: "format", Text: miniFormatText, Cap: formatCap}}
}

// miniWrap renders mini's first user message: the task wrapped in the workflow
// brief, with the machine named so the model picks the right flag dialect. The
// uname comes back through the same shell the commands run in, so a sandboxed
// run describes the sandbox rather than the host.
func miniWrap(runner *Bash, template, workspace string) func(context.Context, provider.Message) provider.Message {
	return func(ctx context.Context, user provider.Message) provider.Message {
		uname := strings.TrimSpace(runner.exec(ctx, "uname -srm").output)
		if uname == "" {
			uname = runtime.GOOS + " " + runtime.GOARCH
		}
		task := messageText(user.Blocks)
		return provider.UserText(MiniInstance(template, task, workspace, uname, runtime.GOOS == "darwin"))
	}
}

// runnableTag is the dropped-block guard's view of the dialect grammar: does
// this fence tag name something that runs. It is a separate function because the
// guard only asks the yes-or-no question and never needs the canonical name.
func runnableTag(tag string) bool {
	_, ok := runnableLang(tag)
	return ok
}
