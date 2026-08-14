package harness

import (
	"fmt"

	"github.com/tamnd/tomo/pkg/provider"
)

// The governors. Each is the mechanism only: the thresholds and the wording are
// preset data (nudges.go), because the five engines set them differently and a
// refactor that harmonised them would be changing behaviour under cover of
// moving code.

// Pace is the family of governors that watch a turn for a shape of not
// converging. All five have the same structure: a counter the loop keeps, a
// threshold that earns a single nudge, and a higher one that ends the turn. Read
// picks the counter out of the state, so the five differ only in what they read
// and what they say.
//
//   - stall, consecutive rounds that took no step the turn had not already taken
//   - no-edit, rounds since the turn last changed a file
//   - churn, how many times the turn has written
//   - sprawl, how many distinct files it has written
//   - rounds, the whole-turn budget kata added, which catches the runaway whose
//     every round looks productive and so trips none of the other four
type Pace struct {
	named
	// Read pulls this governor's counter out of the turn state.
	Read func(*State) int
	// NudgeAt is the count that earns one nudge. Zero disables the nudge.
	NudgeAt int
	// Limit is the count that ends the turn. Zero means this signal only ever
	// nudges, which is right for sprawl: a broad fix can be correct, so the turn
	// is asked to reconsider its reach, never stopped for reaching.
	Limit int
	// Text is what the model is told when the nudge fires.
	Text string

	fired bool
}

func (p *Pace) Round(st *State) Verdict {
	n := p.Read(st)
	if p.Limit > 0 && n >= p.Limit {
		return halt()
	}
	if p.NudgeAt > 0 && n >= p.NudgeAt && !p.fired {
		p.fired = true
		return redirect(p.Text)
	}
	return proceed
}

// Truncation recovers a reply that hit the model's output ceiling before it
// acted. A reasoning model can spend its whole output budget on hidden reasoning
// and come back with a length stop and no action at all; treating that as the
// model ending its turn would abandon the task having done nothing. The bound
// keeps a model that will not stop reasoning from spinning forever.
//
// What happens at the bound is the one place the engines disagreed. The
// tool-call loops ended the turn there, without consulting anything else. The
// code-block loops fell through to the rest of the finish table, so a truncated
// reply that also left a clean worktree still got the no-edit nudge. Both are
// kept, selected by HaltAtCap.
type Truncation struct {
	named
	Text      string
	Cap       int
	HaltAtCap bool

	fired int
}

func (t *Truncation) Finish(st *State) Verdict {
	if st.StopReason != provider.StopMaxTokens {
		return proceed
	}
	if t.fired < t.Cap {
		t.fired++
		return redirect(t.Text)
	}
	if t.HaltAtCap {
		return halt()
	}
	return proceed
}

// TestGuard catches a coding turn that ends having weakened or deleted an
// existing test, which is the shape of "fixing" a failing test by rewriting the
// test rather than the code under test. It is a nudge, not a wall: if editing
// the test really was the job, the model reads this, recognises it, and ends the
// turn again on the next pass.
//
// It only runs when the turn touched something, so a turn that only answered a
// question never pays for the git call.
type TestGuard struct {
	named
	Text string

	fired bool
}

func (g *TestGuard) Finish(st *State) Verdict {
	if g.fired || !st.Touched || !weakensTests(st.Workspace) {
		return proceed
	}
	g.fired = true
	return redirect(g.Text)
}

// VerifyGreen catches the one turn-ending failure that matters most: a coding
// turn that stops while its own last check is still red. A weak model often
// leaves a self-introduced breakage live (a missing import, an undefined name, a
// syntax error the parser would have caught) because it treated writing the edit
// as finishing. This makes verify-to-green the norm.
type VerifyGreen struct {
	named
	Text string

	fired bool
}

func (g *VerifyGreen) Finish(st *State) Verdict {
	if g.fired || !st.Edited || !st.VerifyFailed {
		return proceed
	}
	g.fired = true
	return redirect(g.Text)
}

// DroppedBlock catches a model that tried to create a source file by pasting its
// contents in a fence tagged with that file's language (```go, ```toml). Only
// python and shell blocks execute, so nothing wrote the file and the turn would
// end with it missing. The nudge names the language twice, which is why Text is
// a format string rather than a constant.
type DroppedBlock struct {
	named
	Text string
	// Runnable reports whether a fence tag names a language this surface runs,
	// so a reply that carried a real block alongside the pasted file is not
	// flagged.
	Runnable func(string) bool

	fired bool
}

func (g *DroppedBlock) Finish(st *State) Verdict {
	if g.fired {
		return proceed
	}
	lang, ok := droppedFileBlock(st.Parsed, g.Runnable)
	if !ok {
		return proceed
	}
	g.fired = true
	return redirect(fmt.Sprintf(g.Text, lang, lang))
}

// CleanTree catches a model ending a coding turn with a working tree it never
// changed. Two shapes trigger it, both only on a workspace that can be observed,
// so a model that legitimately finished or only answered a question pays
// nothing. Either it acted and quit without applying a fix, or it did nothing at
// all yet its reply claims it edited or tested, which is a weak model
// hallucinating its tool use in prose and gets a sharper answer.
//
// Persist is the second firing. A model that reaches this again after the first
// nudge has usually decided the task is impossible offline, and telling it the
// environment is offline by design is a different message from telling it to
// write the fix. Empty leaves the guard at a single firing.
type CleanTree struct {
	named
	Text         string
	Hallucinated string
	Persist      string
	Cap          int

	fired int
}

func (g *CleanTree) Finish(st *State) Verdict {
	if g.fired >= g.Cap {
		return proceed
	}
	claimed := looksLikeActing(st.ReplyText)
	if !st.Ran && !claimed {
		return proceed
	}
	if state, ok := st.Worktree(); !ok || state != "" {
		return proceed
	}
	g.fired++
	switch {
	case !st.Ran && claimed:
		return redirect(g.Hallucinated)
	case g.fired == 1 || g.Persist == "":
		return redirect(g.Text)
	default:
		return redirect(g.Persist)
	}
}

// ReproduceFirst catches the false green: the model edits code against a
// reported failure, runs a suite that was green before it started or nothing at
// all, and ends without ever having watched the reported case fail. On the
// swebench sweep this was the dominant residual failure shape, because the fix
// addressed a guess and the pre-existing suite could not tell. It fires only
// when the task reads like a failure report, the turn edited, and nothing failed
// at any point, so a run that reproduced first never pays it.
type ReproduceFirst struct {
	named
	Text string

	fired bool
}

func (g *ReproduceFirst) Finish(st *State) Verdict {
	if g.fired || !st.Edited || st.EverRed || !looksLikeBugReport(st.TaskText) {
		return proceed
	}
	g.fired = true
	return redirect(g.Text)
}

// Converged ends a turn that has already done what it was asked. A round that
// both changed the tree and ended on a green check has completed the
// edit-and-verify contract, and spending another model call asking the model to
// paraphrase its own success buys nothing. The check has to be the round's last
// action, so no later step invalidated it.
type Converged struct{ named }

func (g *Converged) Round(st *State) Verdict {
	if st.RoundWrote && st.RoundVerified && !st.VerifyFailed {
		return halt()
	}
	return proceed
}

// Format answers a reply that carried actions but not in the shape the surface
// accepts. mini demands exactly one bash block per reply and feeds anything else
// back as a format error, ending the turn after a few in a row so a model that
// never produces a parseable action cannot loop forever. A reply cut off at the
// output ceiling gets the cause-first wording instead of being told its format
// was wrong, since it was not.
type Format struct {
	named
	// Text renders the error for a reply that carried n actions, and cutOff says
	// the reply hit the output ceiling.
	Text func(n int, cutOff bool) string
	Cap  int

	run int
}

func (g *Format) Round(*State) Verdict {
	// A round that produced a usable action clears the streak, so the cap counts
	// consecutive failures rather than failures over the whole turn.
	g.run = 0
	return proceed
}

func (g *Format) Finish(st *State) Verdict {
	g.run++
	if g.run >= g.Cap {
		return halt()
	}
	return redirect(g.Text(st.Actions, st.StopReason == provider.StopMaxTokens))
}
