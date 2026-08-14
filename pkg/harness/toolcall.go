package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/tamnd/tomo/pkg/provider"
	"github.com/tamnd/tomo/pkg/tool"
)

// ToolCall is the structured action surface: the model is handed a schema and
// answers with a tool-use block the provider parsed for it. It is what a
// tool-tuned model does best, it carries argument types the model does not have
// to get right in prose, and it gives the loop a class per call, which is what
// the write-volume, blast-radius and verify signals read.
//
// It backs the agent and cx presets. They differed only in their prompt and
// their toolset, never in how a call was read or run, so there is one surface.
type ToolCall struct {
	Registry *tool.Registry
	// Verify decides whether an exec call is running the code to check it. It is
	// a field rather than a constant because the code-block surface reads a
	// different marker list, and a preset that wants a third could pass one.
	Verify func(cmd string) bool
}

// maxToolResult is the backstop cap on a single tool result. The builtin tools
// already elide their own output to 32KB, so this only bites a tool that does
// not (an MCP or custom tool) whose raw result would otherwise be appended whole
// and re-sent on every later round of the turn, where one fat result compounds
// into the largest share of a long run's tokens. It sits just above the builtin
// cap so a builtin result passes through untouched.
const maxToolResult = 48 * 1024

func (s *ToolCall) Name() string { return "toolcall" }

// Decorate passes the prompt through. A structured surface needs no dialect
// hint: the schema is the grammar, and the provider enforces it.
func (s *ToolCall) Decorate(_, system string) string { return system }

func (s *ToolCall) Tools() []provider.Tool { return s.Registry.Defs() }

func (s *ToolCall) Open(_ context.Context, user provider.Message) provider.Message { return user }

func (s *ToolCall) Read(resp *provider.Response) Reply {
	rep := Reply{Blocks: resp.Blocks, Text: messageText(resp.Blocks)}
	if resp.StopReason == provider.StopMaxTokens {
		// The reply hit the output ceiling: it was cut off mid-thought, not the
		// model choosing to stop. Whatever it managed to emit is not acted on,
		// because a call cut off partway through is a call the model did not
		// finish asking for. It goes down the finish path for the truncation
		// governor to answer.
		if len(resp.Blocks) == 0 {
			// An assistant turn with no content cannot be replayed to either wire
			// dialect, so this stands in its place and the history stays valid.
			rep.Blocks = []provider.Block{provider.Text(truncationMark)}
		}
		return rep
	}
	if resp.StopReason != provider.StopToolUse {
		return rep
	}
	for _, b := range resp.Blocks {
		if b.Type != provider.BlockToolUse {
			continue
		}
		a := Action{
			ID:    b.ID,
			Name:  b.Name,
			Input: b.Input,
			Key:   callSig(b.Name, b.Input),
		}
		t, ok := s.Registry.Get(b.Name)
		if !ok {
			a.Unknown = true
			rep.Actions = append(rep.Actions, a)
			continue
		}
		a.Class = t.Class
		a.Touches = t.Class == tool.ClassWrite || t.Class == tool.ClassExec
		a.Write = t.Class == tool.ClassWrite
		if a.Write {
			a.Path = writtenPath(b.Input)
		}
		rep.Actions = append(rep.Actions, a)
	}
	// A tool_use stop with no tool blocks is a provider quirk. It is neither an
	// action nor the model choosing to finish, so no governor is consulted and
	// the turn ends rather than looping on nothing.
	rep.Stop = len(rep.Actions) == 0
	return rep
}

func (s *ToolCall) Run(ctx context.Context, a Action) Result {
	if a.Unknown {
		return Result{Action: a, Output: fmt.Sprintf("no such tool: %s", a.Name), IsError: true}
	}
	t, ok := s.Registry.Get(a.Name)
	if !ok {
		return Result{Action: a, Output: fmt.Sprintf("no such tool: %s", a.Name), IsError: true}
	}
	out, err := t.Run(ctx, a.Input)
	isErr := false
	if err != nil {
		out, isErr = err.Error(), true
	}
	// Head and tail both survive the cut: a long tool result front-loads its
	// frame and back-loads its verdict, and a head-only cut used to eat the
	// verdict.
	return Result{
		Action:  a,
		Output:  tool.Clamp(out, maxToolResult, ""),
		IsError: isErr,
		Verify:  a.Class == tool.ClassExec && s.Verify != nil && s.Verify(shellCommand(a.Input)),
	}
}

func (s *ToolCall) Denied(a Action, reason string) Result {
	return Result{Action: a, Output: reason, IsError: true}
}

func (s *ToolCall) Feed(rs []Result) provider.Message {
	blocks := make([]provider.Block, 0, len(rs))
	for _, r := range rs {
		blocks = append(blocks, provider.Block{
			Type:    provider.BlockToolResult,
			ToolID:  r.Action.ID,
			Content: r.Output,
			IsError: r.IsError,
		})
	}
	return provider.Message{Role: provider.RoleUser, Blocks: blocks}
}

// callSig identifies a tool call by name and exact input, so the loop can tell a
// genuinely new action from one it already took this turn. The input is hashed
// so the seen set stays small on a long run.
func callSig(name string, input []byte) string {
	sum := sha256.Sum256(input)
	return name + ":" + hex.EncodeToString(sum[:8])
}
