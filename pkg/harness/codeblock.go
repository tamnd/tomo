package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tamnd/tomo/pkg/fence"
	"github.com/tamnd/tomo/pkg/provider"
	"github.com/tamnd/tomo/pkg/sandbox"
	"github.com/tamnd/tomo/pkg/tool"
)

// CodeBlock is the code-as-action surface: the model is given no schema at all
// and acts by writing a fenced block, which the engine executes. One primitive,
// no call JSON to get right, and a grammar every model can already write. It is
// what a weak or cheap model handles reliably, and it is the surface oi, kata
// and mini are all built on.
//
// Reading a reply is the shared part and lives here. The two things that
// genuinely differ between those three are the Grammar (which syntax counts as
// an action, and what the prompt asks for) and the Runner (what a block is
// executed by, gated as, and rendered into). Both are fields, so a preset picks
// a pair rather than growing another surface.
type CodeBlock struct {
	// Model selects the dialect, since the grammar is per model.
	Model   string
	Grammar Grammar
	Runner  Runner
	// Wrap wraps the first user message of a fresh session. Nil passes it
	// through, which is what the dialect-driven presets do; mini wraps the task
	// in its instance template.
	Wrap func(ctx context.Context, user provider.Message) provider.Message
	// Verify decides whether a block was running the code to check it.
	Verify func(code string) bool
}

// Grammar is how a model reply becomes a list of blocks, and what the prompt
// asks the model for so the model and the parser agree.
type Grammar struct {
	// Name identifies the grammar in a trace.
	Name string
	// Hint is appended to the system prompt. The dialect grammar returns the
	// model's own hint; a fixed grammar returns nothing, since its prompt already
	// carries the whole rule.
	Hint func(model string) string
	// Parse lifts every block out of the reply, runnable or not. The governor
	// that catches a pasted source file reads the ones that did not run.
	Parse func(model, text string) []fence.Block
	// Runnable maps a fence tag to the language actually executed, and reports
	// whether the tag runs at all.
	Runnable func(tag string) (lang string, ok bool)
	// Salvage rewrites the reply's blocks before they are parsed, for a model
	// that answers a no-tools request with a structured tool call anyway. Nil
	// leaves the reply alone.
	Salvage func([]provider.Block) []provider.Block
	// Exactly, when positive, is how many runnable blocks a reply must carry for
	// the surface to accept it. Anything else is a format error the reply is
	// marked malformed for, which is mini's rule and no one else's.
	Exactly int
}

// Runner executes one block. It owns what the block is gated and traced as, so
// a fenced action reaches the policy gate in the same shape a shell tool call
// would, and it owns what the model is shown afterwards.
type Runner interface {
	// Tool is the pseudo-tool name and class a block is gated and traced under.
	Tool() (name string, class tool.Class)
	// Input renders the gate's and the sink's view of a block, so a policy rule
	// written against a shell command applies to a fenced block carrying it.
	Input(a Action) json.RawMessage
	// Run executes the block. It is called only after the gate allowed it.
	Run(ctx context.Context, a Action) Result
	// Deny renders a refusal in the shape an execution failure takes.
	Deny(a Action, reason string) Result
	// Feed folds a round's results into the message fed back to the model.
	Feed(rs []Result) provider.Message
}

func (s *CodeBlock) Name() string { return "codeblock/" + s.Grammar.Name }

// Decorate appends the grammar's hint to the system prompt. This is the one
// prompt change the loop itself makes, and it is what keeps a model that writes
// JSON or an XML tool call from having its action silently dropped by a parser
// expecting Markdown.
func (s *CodeBlock) Decorate(model, system string) string {
	if s.Grammar.Hint == nil {
		return system
	}
	return system + s.Grammar.Hint(model)
}

// Tools is nil: the model acts by writing a block, not by calling a structured
// tool. This is the whole point of the surface.
func (s *CodeBlock) Tools() []provider.Tool { return nil }

func (s *CodeBlock) Open(ctx context.Context, user provider.Message) provider.Message {
	if s.Wrap == nil {
		return user
	}
	return s.Wrap(ctx, user)
}

func (s *CodeBlock) Read(resp *provider.Response) Reply {
	blocks := resp.Blocks
	if s.Grammar.Salvage != nil {
		// A model handed no schema may still answer with a structured tool call.
		// Lifting it into fenced text keeps the assistant turn text-only and runs
		// the command, instead of dropping an action the model did make.
		blocks = s.Grammar.Salvage(blocks)
	}
	text := messageText(blocks)
	rep := Reply{Blocks: blocks, Text: text, Parsed: s.Grammar.Parse(s.Model, text)}

	name, class := s.Runner.Tool()
	var actions []Action
	for _, b := range rep.Parsed {
		lang, ok := s.Grammar.Runnable(b.Lang)
		if !ok {
			continue
		}
		a := Action{
			Name:  name,
			Class: class,
			Lang:  lang,
			Code:  b.Code,
			Key:   blockSig(b),
			// One exec primitive cannot say what it wrote, so Write and Path stay
			// zero and the loop watches the working tree instead. Touches is always
			// true: running code is the only thing this surface does.
			Touches: true,
		}
		a.Input = s.Runner.Input(a)
		actions = append(actions, a)
	}
	if s.Grammar.Exactly > 0 && len(actions) != s.Grammar.Exactly {
		// The reply did not carry an action in the shape this grammar accepts. It
		// goes down the finish path so a governor answers with the format error,
		// rather than running whatever fragment did parse.
		rep.Malformed = true
		rep.Actions = actions[:0]
		return rep
	}
	rep.Actions = actions
	return rep
}

func (s *CodeBlock) Run(ctx context.Context, a Action) Result {
	r := s.Runner.Run(ctx, a)
	if s.Verify != nil && s.Verify(a.Code) {
		r.Verify = true
	}
	return r
}

func (s *CodeBlock) Denied(a Action, reason string) Result { return s.Runner.Deny(a, reason) }

func (s *CodeBlock) Feed(rs []Result) provider.Message { return s.Runner.Feed(rs) }

// blockSig identifies a runnable block by its language and exact code, so the
// loop can tell a genuinely new action from a re-run of one it already made this
// turn. The code is hashed so the seen set stays small on a long run.
func blockSig(b fence.Block) string {
	sum := sha256.Sum256([]byte(b.Lang + "\x00" + b.Code))
	return hex.EncodeToString(sum[:8])
}

// Dialect is the grammar oi and kata use: the block syntax is chosen per model,
// because models disagree on how to write "run this code" even when the prompt
// asks for Markdown, and a single parser reads one of them and silently drops
// the action from the rest. See pkg/fence.
var Dialect = Grammar{
	Name:     "dialect",
	Hint:     func(model string) string { return fence.For(model).Hint },
	Parse:    func(model, text string) []fence.Block { return fence.For(model).Parse(text) },
	Runnable: runnableLang,
}

// runnableLang maps a fence tag to the canonical language the engine runs, and
// whether it is runnable at all. Only Python and the shell execute; any other
// tag (json, diff, text, or none) is the model formatting prose or data, not
// asking to run it. Keeping the set small keeps the model's mental model of the
// one primitive simple.
func runnableLang(tag string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(tag)) {
	case "python", "py", "python3", "ipython":
		return "python", true
	case "bash", "sh", "shell", "shellscript", "console", "":
		return "shell", true
	default:
		return "", false
	}
}

// maxOutput caps the combined output fed back for one code block. Open
// Interpreter truncates execution output so a runaway command (a full test log,
// a print in a loop) cannot flood the context and get re-sent on every later
// round. Following its truncate_output, the cut keeps the head and the tail and
// elides the middle: a command front-loads context (a traceback's originating
// frame, a test session header) and back-loads the verdict (the exception type,
// the pass/fail summary), so both ends carry signal a one-ended cut would throw
// away. OI's own cap is 2800 characters; a coding task leans on longer test
// output, so the cap here is larger but the rule and the self-summarize hint are
// the same.
const maxOutput = 6 * 1024

const clampAdvice = "; re-run against a smaller target or pipe through tail/grep for the rest"

// Sandboxed is the runner oi and kata share: a block goes to the sandbox as
// python3 -c or sh -c, and comes back as labelled text.
type Sandboxed struct {
	Box       sandbox.Sandbox
	Workspace string
}

func (r *Sandboxed) Tool() (string, tool.Class) { return "execute", tool.ClassExec }

func (r *Sandboxed) Input(a Action) json.RawMessage {
	in, _ := json.Marshal(struct {
		Language string `json:"language"`
		Code     string `json:"code"`
	}{a.Lang, a.Code})
	return in
}

func (r *Sandboxed) Run(ctx context.Context, a Action) Result {
	// A shell block runs under sh -c; a Python block runs with python3 -c,
	// passing the source as a single argument so no shell quoting can mangle it.
	argv := []string{"sh", "-c", a.Code}
	if a.Lang == "python" {
		argv = []string{"python3", "-c", a.Code}
	}
	out, err := r.box().Run(ctx, argv)
	out = tool.Clamp(out, maxOutput, clampAdvice)
	switch {
	case err != nil && out == "":
		return Result{Action: a, Output: err.Error(), IsError: true}
	case err != nil:
		return Result{Action: a, Output: out + "\n[exit: " + err.Error() + "]", IsError: true}
	case out == "":
		return Result{Action: a, Output: "(no output)"}
	default:
		return Result{Action: a, Output: out}
	}
}

func (r *Sandboxed) Deny(a Action, reason string) Result {
	return Result{Action: a, Output: reason, IsError: true}
}

func (r *Sandboxed) Feed(rs []Result) provider.Message {
	blocks := make([]provider.Block, 0, len(rs))
	for _, res := range rs {
		blocks = append(blocks, provider.Text(label(res.Action.Index, res.Action.Of, res.Output, res.IsError)))
	}
	return provider.Message{Role: provider.RoleUser, Blocks: blocks}
}

func (r *Sandboxed) box() sandbox.Sandbox {
	if r.Box != nil {
		return r.Box
	}
	box, _ := sandbox.New("none", r.Workspace)
	return box
}

// label prefixes a result when a round ran more than one block, so the model can
// tell which output belongs to which. A single block needs no prefix, which is
// the common case and keeps the feedback clean.
func label(i, n int, out string, isErr bool) string {
	if n == 1 {
		return out
	}
	tag := fmt.Sprintf("[block %d/%d", i+1, n)
	if isErr {
		tag += ", failed"
	}
	return tag + "]\n" + out
}

// Worktree observes a git working tree through a sandbox, which is how a
// code-as-action preset sees an edit: there is no write tool to count, so a
// change to the tree between rounds is the edit signal. A non-worktree or a git
// error reports Tracked false and the edit-based governors stay silent.
func Worktree(box sandbox.Sandbox, workspace string) func(context.Context) Tree {
	return func(ctx context.Context) Tree {
		if box == nil {
			box, _ = sandbox.New("none", workspace)
		}
		if out, err := box.Run(ctx, []string{"git", "rev-parse", "--is-inside-work-tree"}); err != nil || strings.TrimSpace(out) != "true" {
			return Tree{}
		}
		out, err := box.Run(ctx, []string{"git", "status", "--porcelain"})
		if err != nil {
			return Tree{}
		}
		return Tree{State: out, Paths: dirtyPaths(out), Tracked: true}
	}
}
