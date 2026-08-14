package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/tamnd/tomo/pkg/fence"
	"github.com/tamnd/tomo/pkg/provider"
	"github.com/tamnd/tomo/pkg/sandbox"
	"github.com/tamnd/tomo/pkg/tool"
)

// The mini flavour of the code-block surface. mini-swe-agent's whole argument is
// what it leaves out: one tool, one block per reply, a linear history, a fresh
// subshell every step, and the model ending the run itself. That is a different
// grammar and a different runner from the sandboxed python-or-shell pair, and
// keeping both means an A/B between them measures the harness rather than an
// accidental difference in how output is shaped.

// MiniFinalMarker is how the model submits: a successful command whose output
// starts with this line ends the run. MiniMarkerV1 is the older alias mini v1
// also accepted.
const (
	MiniFinalMarker = "COMPLETE_TASK_AND_SUBMIT_FINAL_OUTPUT"
	MiniMarkerV1    = "MINI_SWE_AGENT_FINAL_OUTPUT"
)

// bashFence is mini's action grammar, verbatim: one ```bash fence, the command
// inside. Anything cuter than a regex would be more than mini is, and it is
// deliberately not the lenient parser in pkg/fence, which accepts an unclosed or
// glued fence that mini would call a format error.
var bashFence = regexp.MustCompile("(?s)```bash\\s*\n(.*?)\n```")

// BashFence is mini's grammar: exactly one bash block per reply, no dialect
// hint (the system prompt is the whole action grammar), and no salvage.
var BashFence = Grammar{
	Name: "bash",
	Parse: func(_, text string) []fence.Block {
		var out []fence.Block
		for _, m := range bashFence.FindAllStringSubmatch(text, -1) {
			out = append(out, fence.Block{Lang: "bash", Code: strings.TrimSpace(m[1])})
		}
		return out
	},
	Runnable: func(tag string) (string, bool) { return "bash", tag == "bash" },
	Exactly:  1,
}

// miniTimeout kills a command the model forgot to bound. mini ships 30s; a
// minute leaves room for a project's test suite while still returning control to
// the model, and the timeout notice teaches it to narrow.
const miniTimeout = 60 * time.Second

// miniEnv mirrors mini's environment block: kill pagers and progress bars, which
// hang or flood a non-interactive shell.
var miniEnv = []string{"PAGER=cat", "MANPAGER=cat", "LESS=-R", "PIP_PROGRESS_BAR=off", "TQDM_DISABLE=1"}

// Bash is mini's runner: every command runs in a fresh shell rooted at the
// workspace, which is mini's subprocess.run. A confined sandbox, when
// configured, carries the execution instead so the preset honours the same
// confinement the others do.
type Bash struct {
	Box       sandbox.Sandbox
	Workspace string
	// Timeout kills a single command. Zero means miniTimeout.
	Timeout time.Duration
}

func (r *Bash) Tool() (string, tool.Class) { return "bash", tool.ClassExec }

func (r *Bash) Input(a Action) json.RawMessage {
	in, _ := json.Marshal(struct {
		Command string `json:"command"`
	}{a.Code})
	return in
}

func (r *Bash) Run(ctx context.Context, a Action) Result {
	res := r.exec(ctx, a.Code)
	// The sink is shown the command's own output; the model is shown the rendered
	// observation around it. Raw carries the first so a front end reports what
	// actually happened rather than the framing.
	out := Result{Action: a, Raw: res.output, IsError: res.code != 0}
	switch {
	case res.timedOut:
		out.Output = miniTimeoutNotice(a.Code, res.output)
	case miniSubmitted(res):
		// A successful command whose first line is the marker is the model
		// submitting. The run is over and nothing is fed back.
		out.Done = true
	default:
		out.Output = miniObservation(res)
	}
	return out
}

func (r *Bash) Deny(a Action, reason string) Result {
	return Result{Action: a, Output: miniObservation(miniResult{output: reason + "\n", code: -1}), Raw: reason, IsError: true}
}

// Feed hands the observation straight back as the next user message. mini's
// history is one message per step and nothing else, which is the point.
func (r *Bash) Feed(rs []Result) provider.Message {
	return provider.UserText(rs[len(rs)-1].Output)
}

// miniResult is one command's outcome: combined stdout and stderr, the exit
// code, and whether the timeout killed it. A command that could not start folds
// its error into the output with code -1, so the model sees it as an observation
// rather than the engine dying.
type miniResult struct {
	output   string
	code     int
	timedOut bool
}

func (r *Bash) exec(ctx context.Context, command string) miniResult {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = miniTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var out string
	var err error
	if r.Box != nil && r.Box.Name() != "none" {
		out, err = r.Box.Run(cctx, []string{"bash", "-c", command})
	} else {
		cmd := exec.CommandContext(cctx, "bash", "-c", command)
		cmd.Dir = r.Workspace
		cmd.Env = append(os.Environ(), miniEnv...)
		// A killed command can leave children holding the pipe; WaitDelay forces
		// the collect so a timeout returns the partial output.
		cmd.WaitDelay = 5 * time.Second
		var raw []byte
		raw, err = cmd.CombinedOutput()
		out = string(raw)
	}

	res := miniResult{output: out}
	if cctx.Err() != nil && ctx.Err() == nil {
		res.timedOut = true
		res.code = -1
		return res
	}
	var xe *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &xe):
		res.code = xe.ExitCode()
	default:
		if res.output != "" && res.output[len(res.output)-1] != '\n' {
			res.output += "\n"
		}
		res.output += "An error occurred while executing the command: " + err.Error() + "\n"
		res.code = -1
	}
	return res
}

// miniSubmitted reports the submission: the first non-blank line of a successful
// command's output is the marker. A failing command with the marker is not a
// submission; the model sees the error and retries, exactly mini's rule.
func miniSubmitted(r miniResult) bool {
	if r.code != 0 {
		return false
	}
	first, _, _ := strings.Cut(strings.TrimLeft(r.output, " \t\r\n"), "\n")
	return strings.TrimSpace(first) == MiniFinalMarker || strings.TrimSpace(first) == MiniMarkerV1
}

// Observation shaping, mini's numbers: an output under miniOutputLimit is shown
// whole; a longer one keeps the head and the tail and tells the model to ask a
// narrower question instead.
const (
	miniOutputLimit = 10000
	miniEdge        = 5000
)

const miniOverlongWarning = `<warning>
The output of your last command was too long.
Please try a different command that produces less output.
If you're looking at a file you can try use head, tail or sed to view a smaller number of lines selectively.
If you're using grep or find and it produced too much output, you can use a more selective search pattern.
If you really need to see something from the full command's output, you can redirect output to a file and then search in that file.
</warning>`

func miniObservation(r miniResult) string {
	return fmt.Sprintf("<returncode>%d</returncode>\n%s", r.code, miniClip(r.output))
}

func miniClip(out string) string {
	if len(out) < miniOutputLimit {
		return "<output>\n" + out + "</output>"
	}
	return fmt.Sprintf("%s\n<output_head>\n%s\n</output_head>\n<elided_chars>\n%d characters elided\n</elided_chars>\n<output_tail>\n%s\n</output_tail>",
		miniOverlongWarning, out[:miniEdge], len(out)-2*miniEdge, out[len(out)-miniEdge:])
}

// miniTimeoutNotice is what the model sees when its command was killed at the
// time limit: the partial output plus the nudge mini gives.
func miniTimeoutNotice(command, out string) string {
	return fmt.Sprintf("The last command <command>%s</command> timed out and has been killed.\nThe output of the command was:\n%s\nPlease try another command and make sure to avoid those requiring interactive input.",
		command, miniClip(out))
}
