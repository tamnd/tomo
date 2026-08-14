// Package harness is one turn loop with four seams.
//
// tomo grew five agent loops. They are picked by a string in cli.buildLoop and
// they share code by copy: four governor.go files, five prompt.go files, three
// exec.go files, two compaction implementations. Reading them side by side, the
// five differ in four places and agree everywhere else.
//
//   - The action surface. Structured tool calls, or a fenced code block the
//     engine executes.
//   - The system prompt.
//   - The governor, which is the set of conditions under which a turn stops.
//   - The history projection, which is what compaction does to the payload.
//
// Streaming, retry, the policy gate, taint tracking, result clamping, the sink
// and the sandbox were already shared or were copied without divergence. Make
// those four into seams and an engine stops being a package and becomes a
// preset: a named list of which component fills each seam.
//
// The proof this is a refactor and not a rewrite is pkg/enginetest. It records
// the exact provider.Request each loop builds at each step and compares it byte
// for byte against a fixture captured from the five original engines. Two loops
// that put identical requests on the wire are indistinguishable to a model,
// which is a stronger claim than any set of behavioural assertions.
package harness

import (
	"context"
	"time"

	"github.com/tamnd/tomo/pkg/agent"
	"github.com/tamnd/tomo/pkg/provider"
)

// Engine runs one turn loop over the four seams. A preset (preset.go) is a
// constructor that fills them in; nothing else in tomo should be assembling one
// field at a time.
type Engine struct {
	Provider provider.Provider
	Model    string
	// System is the assembled system prompt. The surface may decorate it with a
	// dialect hint, which is the one prompt change the loop itself makes.
	System string
	// Surface is how the model is given the ability to act, and how the result
	// of acting is put back in front of it.
	Surface ActionSurface
	// Governors is a factory, not a slice: a governor carries per-turn state
	// (how many times it has fired, how deep a stall is), so each turn gets a
	// fresh set. Called once at the top of Turn.
	Governors func() []Governor
	// Projector shapes the stored transcript into the payload. A nil projector
	// sends the transcript exactly as the loop built it.
	Projector Projector
	// Gate is the policy check consulted before and after every action. A nil
	// gate allows everything, which is only appropriate for tests.
	Gate agent.Gate
	// Workspace is where the tools and the sandbox are rooted. The governors
	// that read the working tree need it; the rest do not.
	Workspace string
	// Watch observes the workspace so the loop can tell a round that changed
	// something from one that only looked. It is set by the code-as-action
	// presets, which have one primitive and no write tool to count, and left nil
	// by the tool-call presets, which count write-class calls instead.
	Watch func(ctx context.Context) Tree
	// MaxRounds caps the model calls in one turn. Zero means unbounded, the
	// normal mode: the governors, not a fixed length, decide when a productive
	// run ends. A positive value is a hard budget for a probe or an A/B run.
	MaxRounds int
}

// maxCallRetries is how many extra times a single model call is retried when the
// upstream fails it transiently: a dropped stream, a 5xx, a 429, a network
// hiccup. Re-issuing sends the same history, so the retry is cheap next to
// restarting the task. All five engines used this number.
const maxCallRetries = 3

// Turn runs one user turn to completion and returns every message it generated,
// the user message first, so the caller can persist them. On error the messages
// so far come back too, so a partial turn is not lost.
func (e *Engine) Turn(ctx context.Context, history []provider.Message, user provider.Message, sink agent.Sink) ([]provider.Message, error) {
	system := e.Surface.Decorate(e.Model, e.System)
	first := user
	if len(history) == 0 {
		first = e.Surface.Open(ctx, user)
	}
	turn := []provider.Message{first}

	govs := []Governor(nil)
	if e.Governors != nil {
		govs = e.Governors()
	}
	st := &State{
		TaskText:  messageText(first.Blocks),
		Workspace: e.Workspace,
		Worktree:  func() (string, bool) { return e.worktree(ctx) },
	}
	// seen is every action the turn has taken, so the stall signal can tell a
	// genuinely new step from one already taken. files is the distinct paths the
	// turn has written, which is the blast-radius signal.
	seen := map[string]bool{}
	files := map[string]bool{}
	// The workspace baseline is captured lazily, on the first round that acts,
	// so a turn that only answers a question pays no git probe.
	var base Tree
	baselined := false

	for {
		if e.MaxRounds > 0 && st.Round >= e.MaxRounds {
			return turn, nil
		}
		st.Round++
		req := provider.Request{
			Model:    e.Model,
			System:   system,
			Messages: e.project(concat(history, turn)),
			Tools:    e.Surface.Tools(),
		}
		resp, err := e.stream(ctx, req, sink)
		if err != nil {
			return turn, err
		}
		rep := e.Surface.Read(resp)
		turn = append(turn, provider.Message{Role: provider.RoleAssistant, Blocks: rep.Blocks})
		st.StopReason = resp.StopReason
		st.ReplyText = rep.Text
		st.Parsed = rep.Parsed
		st.Actions = len(rep.Actions)

		if rep.Stop {
			// The surface read the reply as ending the turn outright, with no
			// governor consulted. Today that is one case: a provider that answers
			// a tool-call request with a tool_use stop and no tool block.
			return turn, nil
		}
		if len(rep.Actions) == 0 || rep.Malformed {
			// The model produced nothing to run, so it is trying to end the turn.
			// The governors get their say in table order and the first objection
			// wins the round.
			v := finish(govs, st)
			switch v.Decision {
			case Redirect:
				turn = append(turn, provider.UserText(v.Text))
				continue
			case Halt:
				return turn, nil
			}
			return turn, nil
		}

		st.Ran = true
		if e.Watch != nil && !baselined {
			base = e.Watch(ctx)
			baselined = true
		}
		st.RoundNew = false
		for _, a := range rep.Actions {
			if !seen[a.Key] {
				seen[a.Key] = true
				st.RoundNew = true
			}
		}

		results := make([]Result, 0, len(rep.Actions))
		st.RoundWrote, st.RoundVerified = false, false
		for i, a := range rep.Actions {
			a.Last = i == len(rep.Actions)-1
			a.Index, a.Of = i, len(rep.Actions)
			if a.Touches {
				st.Touched = true
			}
			if a.Write {
				st.RoundWrote = true
				st.Writes++
				st.Edited = true
				if a.Path != "" {
					files[a.Path] = true
				}
			}
			r := e.run(ctx, a, sink)
			results = append(results, r)
			if r.IsError {
				st.EverRed = true
			}
			if r.Verify {
				st.VerifyFailed = r.IsError
				st.RoundVerified = a.Last
			}
			if r.Done {
				// The surface says the model submitted, which ends the run with
				// nothing further fed back. Only mini's marker does this.
				return turn, nil
			}
		}

		// A cancelled turn stops here rather than on the next model call, so the
		// caller gets the cancellation instead of whatever the provider makes of a
		// dead context. mini did this already; the other four ended up in the same
		// place one round later, by a less direct route.
		if err := ctx.Err(); err != nil {
			return turn, err
		}

		// The code-as-action surfaces have no write tool to count, so an edit is
		// observed as a change to the working tree between rounds.
		if e.Watch != nil && base.Tracked {
			if curr := e.Watch(ctx); curr.Tracked {
				if curr.State != base.State {
					st.RoundWrote = true
					st.Edited = true
					st.Writes++
					// The new state becomes the mark the next round is measured
					// against, but the dirty set stays the turn's opening one: a path
					// already dirty when the turn began is not this turn's doing.
					base.State = curr.State
				}
				for p := range curr.Paths {
					if !base.Paths[p] {
						files[p] = true
					}
				}
			}
		}
		if st.RoundNew {
			st.Stall = 0
		} else {
			st.Stall++
		}
		if st.RoundWrote {
			st.SinceEdit = 0
		} else {
			st.SinceEdit++
		}
		st.Files = len(files)

		// A hard bound ends the turn with this round's results recorded; the
		// softer thresholds append a one-time nudge to those results. Every
		// governor is asked for a bound before any nudge is appended, so a turn
		// that is over a limit does not also pay for a nudge it will never read.
		stop, nudges := round(govs, st)
		msg := e.Surface.Feed(results)
		if stop {
			turn = append(turn, msg)
			return turn, nil
		}
		for _, n := range nudges {
			msg.Blocks = append(msg.Blocks, provider.Text(n))
		}
		turn = append(turn, msg)
	}
}

// run puts one action through the policy gate and the surface. A denied call
// comes back as the gate's reason in the shape an execution error takes, so the
// model can react to either. The gate is a fixed stage, not an extension point:
// a surface can decide what an action is, but it cannot decide whether the
// action is allowed.
func (e *Engine) run(ctx context.Context, a Action, sink agent.Sink) Result {
	if a.Unknown {
		return e.Surface.Run(ctx, a)
	}
	if sink != nil {
		sink.ToolStart(a.Name, a.Input)
	}
	if e.Gate != nil {
		if allowed, reason := e.Gate.Allow(ctx, a.Name, a.Class, a.Input); !allowed {
			if sink != nil {
				sink.ToolEnd(a.Name, reason, true)
			}
			return e.Surface.Denied(a, reason)
		}
	}
	r := e.Surface.Run(ctx, a)
	if e.Gate != nil {
		e.Gate.Ingested(a.Name, a.Class, r.IsError)
	}
	if sink != nil {
		sink.ToolEnd(a.Name, r.Sunk(), r.IsError)
	}
	return r
}

// stream runs one model call, retrying a transient upstream failure with a short
// backoff. A permanent error (a 400, a 401) returns on the first try.
func (e *Engine) stream(ctx context.Context, req provider.Request, sink agent.Sink) (*provider.Response, error) {
	var resp *provider.Response
	var err error
	for attempt := 0; ; attempt++ {
		resp, err = e.Provider.Stream(ctx, req, func(ev provider.Event) {
			if sink != nil && ev.Type == provider.EventText {
				sink.Text(ev.Text)
			}
		})
		if err == nil || attempt >= maxCallRetries || !provider.Transient(err) {
			return resp, err
		}
		// Back off a little before retrying: 250ms, 500ms, 1s.
		delay := 250 * time.Millisecond << attempt
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}

// project shapes the stored transcript into the payload. A nil projector sends
// it unchanged, which is what every preset does until compaction is configured.
func (e *Engine) project(msgs []provider.Message) []provider.Message {
	if e.Projector == nil {
		return msgs
	}
	return e.Projector.Project(msgs)
}

// Tree is one observation of the workspace.
type Tree struct {
	// State changes when the tree changes. It is opaque: git porcelain for one
	// preset, porcelain plus a content hash per dirty path for another, since
	// porcelain alone cannot see an edit to a file that was already untracked.
	State string
	// Paths is the set of paths the tree currently reports as changed, which is
	// the blast-radius signal.
	Paths map[string]bool
	// Tracked is false when there is nothing to watch, which is what a tool-call
	// preset and a plain directory both look like. The edit-based governors stay
	// silent on an untracked workspace, so they never fire on a guess.
	Tracked bool
}

// worktree is the governors' view of the workspace: the state and whether there
// is anything to watch.
func (e *Engine) worktree(ctx context.Context) (string, bool) {
	if e.Watch == nil {
		return "", false
	}
	t := e.Watch(ctx)
	return t.State, t.Tracked
}

// messageText joins the text blocks of a message, which is where a task
// statement and a model's prose both live.
func messageText(blocks []provider.Block) string {
	n := 0
	for _, b := range blocks {
		if b.Type == provider.BlockText {
			n += len(b.Text)
		}
	}
	if n == 0 {
		return ""
	}
	out := make([]byte, 0, n)
	for _, b := range blocks {
		if b.Type == provider.BlockText {
			out = append(out, b.Text...)
		}
	}
	return string(out)
}

func concat(a, b []provider.Message) []provider.Message {
	out := make([]provider.Message, 0, len(a)+len(b))
	out = append(out, a...)
	return append(out, b...)
}
