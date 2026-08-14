package harness

import (
	"context"
	"encoding/json"

	"github.com/tamnd/tomo/pkg/fence"
	"github.com/tamnd/tomo/pkg/provider"
	"github.com/tamnd/tomo/pkg/tool"
)

// ActionSurface is the first and widest seam: how a model is given the ability
// to act, and how the result of acting is put back in front of it. tomo ships
// two, and they are the two the field has converged on. A structured tool call
// is what a tool-tuned model does best and what carries a schema; a fenced code
// block is what a weak or cheap model writes reliably when it cannot be trusted
// to emit well-formed call JSON.
//
// The surface owns everything about the shape of an action and nothing about
// whether it is permitted. The policy gate sits in the loop between Read and
// Run as a fixed stage, so a surface can decide what an action is but never
// whether it may happen.
type ActionSurface interface {
	// Name identifies the surface in a trace.
	Name() string
	// Decorate returns the system prompt as this surface needs it. The
	// code-block surfaces append the model's own dialect hint here, so the model
	// and the parser agree on the syntax of an action.
	Decorate(model, system string) string
	// Tools is the schema put on every request, or nil for a surface whose only
	// action is code. It is called once per round, so it must be cheap.
	Tools() []provider.Tool
	// Open wraps the first user message of a fresh session. Most surfaces pass
	// it through; mini wraps the task in its instance template.
	Open(ctx context.Context, user provider.Message) provider.Message
	// Read turns a model reply into the assistant message to record and the
	// actions to run.
	Read(resp *provider.Response) Reply
	// Run executes one action. It is called only after the gate allowed it.
	Run(ctx context.Context, a Action) Result
	// Denied renders a refusal in the same shape an execution failure takes, so
	// a policy denial is something the model can work around rather than an
	// error it cannot see.
	Denied(a Action, reason string) Result
	// Feed folds a round's results into the message fed back to the model.
	Feed(rs []Result) provider.Message
}

// Reply is one model reply read through a surface.
type Reply struct {
	// Blocks is the assistant message to record. It is usually the reply
	// verbatim; a surface may rewrite it, and two do. The tool-call surface
	// substitutes a marker for a reply cut off at the output ceiling with
	// nothing in it, since an empty assistant turn cannot be replayed to either
	// wire dialect. The code-block surface lifts a stray structured tool call
	// into fenced text, so the action is not silently dropped.
	Blocks []provider.Block
	// Actions is what the model asked to have done, in order.
	Actions []Action
	// Parsed is every block the reply carried, runnable or not. The
	// dropped-file-write governor reads it: a model that pastes a source file in
	// a ```go fence expecting it to be saved leaves nothing to run and nothing
	// on disk, and the difference between that and a plain answer is here.
	Parsed []fence.Block
	// Text is the reply's prose, which the governors that read what the model
	// claimed to have done are matched against.
	Text string
	// Malformed says the reply carried actions but not in the shape this surface
	// accepts, so it goes down the finish path for a governor to answer. Only
	// mini uses it, where anything other than exactly one bash block is a format
	// error the model is told to correct.
	Malformed bool
	// Stop ends the turn outright, with no governor consulted. It is the one
	// provider quirk the loop carries: a tool_use stop that arrived with no tool
	// block, which is neither an action nor the model choosing to finish.
	Stop bool
}

// Action is one thing the model asked to have done, in the one shape the gate
// and the governors read. A tool call fills ID, Name, Input and Class; a code
// block fills Lang and Code and synthesises the rest, so a fenced block is
// gated as class exec exactly like a shell tool call.
type Action struct {
	// ID is the provider's tool-use id, empty for a code block.
	ID string
	// Name is what the gate and the sink see: a tool name, or the pseudo-tool a
	// code-block surface executes through.
	Name string
	// Input is the gate's and the sink's view of the arguments. A code block
	// synthesises it, so a policy rule written against a shell command applies
	// to a fenced block carrying the same command.
	Input json.RawMessage
	// Class is the policy class. A code block is always ClassExec.
	Class tool.Class
	// Lang and Code carry a fenced block. Empty for a tool call.
	Lang, Code string
	// Key identifies this action for the stall signal, so the loop can tell a
	// genuinely new step from one the turn already took. The surface chooses
	// what makes two actions the same.
	Key string
	// Write says this action can change a file, and Path names the file when it
	// can be read cheaply. Together they are the write-volume and blast-radius
	// signals. A code-block surface leaves both zero and the loop watches the
	// working tree instead, since one exec primitive cannot say what it wrote.
	Write bool
	Path  string
	// Touches says this action can change something outside the conversation,
	// which is what makes an end-of-turn test check worth a git call.
	Touches bool
	// Unknown says the surface could not resolve this action to anything
	// runnable, which today means a model that called a tool that does not
	// exist. The loop hands it straight back to the surface to answer, with no
	// gate and no sink: nothing ran, so there is no policy question to ask and a
	// front end that showed a call starting and failing would be reporting a call
	// the model made up.
	Unknown bool
	// Index, Of and Last place the action in its round, which is how a result is
	// labelled when a reply carried more than one.
	Index, Of int
	Last      bool
}

// Result is what came back from one action.
type Result struct {
	// Action is the action this answers, so Feed can label it.
	Action Action
	// Output is what the model sees.
	Output string
	// Raw is what the sink sees, when that differs. mini shows the front end the
	// command's own output and shows the model a rendered observation around it.
	// Empty means the sink sees Output.
	Raw string
	// IsError marks a failure, which every governor that watches for a red check
	// reads.
	IsError bool
	// Verify says this action was running the code to check it (a test runner, a
	// build, a type gate) rather than exploring or setting up. A failing check is
	// a turn that is not finished; a failing grep is not.
	Verify bool
	// Done says the model submitted and the run is over, with nothing fed back.
	// Only mini's marker sets it.
	Done bool
}

// Sunk is what the sink is shown for this result.
func (r Result) Sunk() string {
	if r.Raw != "" {
		return r.Raw
	}
	return r.Output
}
