package harness

import "github.com/tamnd/tomo/pkg/fence"

// Governor is the third seam: the set of conditions under which a turn stops.
//
// A turn ends when the model decides it is done, and nothing bounds a turn that
// keeps acting without getting anywhere. Across the five engines this grew into
// eleven local variables in one loop and four copies of a governor.go, all
// re-implementing the same fire-once bookkeeping by hand. Here a governor is one
// value with per-turn state of its own, and a preset is an ordered list of them.
//
// The two methods are the two moments a turn can be steered. Round is consulted
// after a round that acted, where a governor can append a nudge to that round's
// results or end the turn outright. Finish is consulted when the model produced
// nothing to run, which is the model trying to end the turn, where a governor can
// object once and send it back to work.
//
// A governor may object or abstain. It cannot admit: nothing it returns can let
// a turn past a bound another governor set, and nothing it returns reaches the
// policy gate, which is not on this seam at all.
type Governor interface {
	// Name identifies the governor in a trace and in a test failure.
	Name() string
	// Round is consulted after a round that acted, in table order. A Redirect is
	// appended to that round's results; a Halt ends the turn with those results
	// recorded. Every governor is asked before any Redirect is appended, so a
	// turn that is already over a bound does not also pay for a nudge.
	Round(*State) Verdict
	// Finish is consulted when the model produced nothing to run, in table
	// order, and the first objection wins the round. A Redirect is fed back as a
	// user message and the turn continues; a Halt ends it.
	Finish(*State) Verdict
}

// Decision is what a governor wants done.
type Decision uint8

const (
	// Proceed is no opinion, which is what a governor says almost every round.
	Proceed Decision = iota
	// Redirect feeds text back to the model and keeps the turn going.
	Redirect
	// Halt ends the turn.
	Halt
)

// Verdict is a governor's answer.
type Verdict struct {
	Decision Decision
	Text     string
}

var proceed = Verdict{}

func redirect(text string) Verdict { return Verdict{Decision: Redirect, Text: text} }

func halt() Verdict { return Verdict{Decision: Halt} }

// State is the turn as a governor sees it. The loop writes it; governors only
// read it, so two governors reading the same signal cannot disagree about it.
type State struct {
	// Round is how many model calls this turn has made, counting the one whose
	// reply is being judged.
	Round int
	// Actions is how many actions the reply carried.
	Actions int
	// StopReason is the provider's reason for ending the reply, which is how a
	// reply cut off at the output ceiling is told from a model choosing to stop.
	StopReason string
	// ReplyText is the prose of the reply being judged.
	ReplyText string
	// TaskText is the user message that opened the turn.
	TaskText string
	// Parsed is every block the reply carried, runnable or not.
	Parsed []fence.Block
	// Ran says the turn has acted at least once, so a governor can weigh in on a
	// coding turn without touching a turn that only answered a question.
	Ran bool
	// Touched says the turn ran something that can change files, so an
	// end-of-turn check only pays for a git call when it might matter.
	Touched bool
	// Edited says the turn changed a file, which is what makes it a coding turn.
	Edited bool
	// EverRed says some action failed at some point this turn, which is the
	// proof a model watched the reported failure happen.
	EverRed bool
	// VerifyFailed is the result of the turn's most recent check.
	VerifyFailed bool
	// RoundNew, RoundWrote and RoundVerified describe the round just finished: it
	// took a step it had not taken before, it changed a file, and its last action
	// was a check.
	RoundNew, RoundWrote, RoundVerified bool
	// Stall is consecutive rounds that took no step the turn had not already
	// taken. SinceEdit is rounds since the turn last changed a file. Writes is
	// how many times it has written. Files is how many distinct files it has
	// written.
	Stall, SinceEdit, Writes, Files int
	// Workspace is where the tools are rooted, for a governor that shells out.
	Workspace string
	// Worktree observes the working tree, reporting tracked=false when there is
	// nothing to watch. The loop binds the turn's context into it, so a governor
	// never has to carry one.
	Worktree func() (string, bool)
}

// round asks every governor for a bound, then collects the nudges. Two passes
// on purpose: a turn that is over a limit is ending, and appending a nudge it
// will never read costs tokens and fires a one-shot guard for nothing.
func round(govs []Governor, st *State) (stop bool, nudges []string) {
	verdicts := make([]Verdict, len(govs))
	for i, g := range govs {
		verdicts[i] = g.Round(st)
		if verdicts[i].Decision == Halt {
			stop = true
		}
	}
	if stop {
		return true, nil
	}
	for _, v := range verdicts {
		if v.Decision == Redirect {
			nudges = append(nudges, v.Text)
		}
	}
	return false, nudges
}

// finish walks the table in order and returns the first governor's objection.
// One objection per round: the model gets one thing to fix, not a list.
func finish(govs []Governor, st *State) Verdict {
	for _, g := range govs {
		if v := g.Finish(st); v.Decision != Proceed {
			return v
		}
	}
	return proceed
}

// named is the do-nothing base every governor embeds, so a governor that only
// cares about one of the two moments writes one method.
type named string

func (n named) Name() string       { return string(n) }
func (named) Round(*State) Verdict { return proceed }

func (named) Finish(*State) Verdict { return proceed }
