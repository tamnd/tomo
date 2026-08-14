// Package enginetest captures what an engine actually puts on the wire.
//
// Every engine in tomo ends up doing the same thing: build a provider.Request,
// stream it, act on the reply, repeat. What differs between them is the system
// prompt, the tool schema, and the shape of the messages they assemble. That is
// exactly what a model sees and the only thing it can react to, so it is what a
// refactor has to preserve.
//
// This package drives an engine with a scripted provider that records every
// request instead of sending it. The recorded requests are checked in as golden
// files. If a change leaves all five engines producing byte-identical requests,
// no model can tell the difference, which is a much stronger claim than a suite
// of behavioural assertions and costs a lot less to maintain.
package enginetest

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/tamnd/tomo/pkg/agent"
	"github.com/tamnd/tomo/pkg/provider"
)

// Engine is the one method every tomo loop has in common. It matches the
// unexported engine interface in cli, restated here so this package does not
// depend on the command layer.
type Engine interface {
	Turn(ctx context.Context, history []provider.Message, user provider.Message, sink agent.Sink) ([]provider.Message, error)
}

// Discard is an agent.Sink that throws everything away.
type Discard struct{}

func (Discard) Text(string)                       {}
func (Discard) ToolStart(string, json.RawMessage) {}
func (Discard) ToolEnd(string, string, bool)      {}

// Recorder is a provider.Provider that never talks to a model. It appends every
// request it is handed to Requests and answers from Script in order. Running off
// the end of the script is a hard error rather than a silent empty reply, since
// a loop that made more calls than the script planned for is exactly the kind of
// change the golden test exists to catch.
type Recorder struct {
	// Script is the replies to hand back, in order.
	Script []*provider.Response
	// Requests holds every request the engine built, in order.
	Requests []provider.Request

	next int
}

// Stream records the request and returns the next scripted reply. Text blocks in
// the reply are emitted as deltas so a loop that streams to its sink behaves the
// way it would against a real provider.
func (r *Recorder) Stream(ctx context.Context, req provider.Request, emit func(provider.Event)) (*provider.Response, error) {
	r.Requests = append(r.Requests, cloneRequest(req))
	if r.next >= len(r.Script) {
		return nil, fmt.Errorf("enginetest: engine made call %d, script has %d", r.next+1, len(r.Script))
	}
	resp := r.Script[r.next]
	r.next++
	if emit != nil {
		for _, b := range resp.Blocks {
			switch b.Type {
			case provider.BlockText:
				emit(provider.Event{Type: provider.EventText, Text: b.Text})
			case provider.BlockToolUse:
				emit(provider.Event{Type: provider.EventToolUse, Name: b.Name})
			}
		}
	}
	return resp, nil
}

// Calls is how many requests the engine actually made.
func (r *Recorder) Calls() int { return len(r.Requests) }

// cloneRequest deep copies the parts of a request a golden compares, so a loop
// that reuses and mutates its message slice between rounds cannot rewrite what
// was already recorded. Two of the five engines do exactly that.
func cloneRequest(req provider.Request) provider.Request {
	out := provider.Request{Model: req.Model, System: req.System}
	out.Tools = append([]provider.Tool(nil), req.Tools...)
	for _, m := range req.Messages {
		cp := provider.Message{Role: m.Role}
		cp.Blocks = append([]provider.Block(nil), m.Blocks...)
		out.Messages = append(out.Messages, cp)
	}
	return out
}

// Reply builds a plain text reply that ends the turn.
func Reply(text string) *provider.Response {
	return &provider.Response{
		Blocks:     []provider.Block{provider.Text(text)},
		StopReason: provider.StopEndTurn,
	}
}

// ToolCall builds a reply asking for one tool call.
func ToolCall(id, name, input string) *provider.Response {
	return &provider.Response{
		Blocks: []provider.Block{{
			Type:  provider.BlockToolUse,
			ID:    id,
			Name:  name,
			Input: json.RawMessage(input),
		}},
		StopReason: provider.StopToolUse,
	}
}

// CodeBlock builds a reply carrying one fenced block, which is how the oi, kata
// and mini engines are asked to act.
func CodeBlock(prose, lang, code string) *provider.Response {
	text := prose + "\n\n```" + lang + "\n" + code + "\n```\n"
	return &provider.Response{
		Blocks:     []provider.Block{provider.Text(text)},
		StopReason: provider.StopEndTurn,
	}
}
