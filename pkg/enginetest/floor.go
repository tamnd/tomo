package enginetest

import "github.com/tamnd/tomo/pkg/provider"

// bytesPerToken is the characters-to-tokens ratio the compaction code already
// uses to price a transcript without a real tokenizer. Four is the usual figure
// for English and code. Reusing it here keeps one estimate in the tree instead
// of two that drift.
const bytesPerToken = 4

// Cost is the size of one request, split into the parts a change can move
// independently. The split matters more than the total: a floor that went up by
// 300 tokens tells you nothing, and a floor that went up by 300 tokens in the
// tool schema tells you somebody added a tool.
type Cost struct {
	System   int `json:"system"`
	Tools    int `json:"tools"`
	Messages int `json:"messages"`
	Total    int `json:"total"`
}

// Measure estimates what a request costs before it is sent.
//
// This is an estimate and it is not the number tomo publishes. The published
// 00-hello figure comes from tomo-labs, which runs the real binary against the
// real model through a recording proxy and reads the provider's own accounting.
// This function exists so a unit test can catch prompt inflation in seconds
// instead of in a container sweep. scripts/bench-engines.sh runs the sweep and
// is what settles whether a change that stayed under the floor actually held up
// over whole runs.
func Measure(req provider.Request) Cost {
	c := Cost{System: estimate(len(req.System))}
	for _, t := range req.Tools {
		// Name, description and schema all go on the wire, plus a few tokens of
		// per-tool structure that every dialect adds in some form.
		c.Tools += estimate(len(t.Name)+len(t.Description)+len(t.Schema)) + 4
	}
	for _, m := range req.Messages {
		// Each message carries a role and an envelope before any content.
		c.Messages += 4
		for _, b := range m.Blocks {
			c.Messages += estimate(len(b.Text) + len(b.Content) + len(b.Input) + len(b.Name))
		}
	}
	c.Total = c.System + c.Tools + c.Messages
	return c
}

func estimate(n int) int {
	if n == 0 {
		return 0
	}
	return (n + bytesPerToken - 1) / bytesPerToken
}

// Floor is the ceiling a preset's first request must stay under, checked in as
// a literal. Raising one is a deliberate edit that needs a reason in the commit
// message, which is the only thing that actually holds a token budget: prompt
// inflation arrives one plausible section at a time and no amount of good
// intention catches it.
type Floor struct {
	Preset string
	System int
	Tools  int
	Total  int
}

// Check reports every part of the cost that is over its floor. It reports all of
// them rather than the first, because when a change pushes two parts over at
// once you want to see both.
func (f Floor) Check(c Cost) []string {
	var over []string
	if f.System > 0 && c.System > f.System {
		over = append(over, report("system prompt", c.System, f.System))
	}
	if f.Tools > 0 && c.Tools > f.Tools {
		over = append(over, report("tool schema", c.Tools, f.Tools))
	}
	if f.Total > 0 && c.Total > f.Total {
		over = append(over, report("total", c.Total, f.Total))
	}
	return over
}

func report(what string, got, floor int) string {
	return what + ": " + itoa(got) + " tokens, floor is " + itoa(floor) + " (over by " + itoa(got-floor) + ")"
}
