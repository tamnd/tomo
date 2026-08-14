package enginetest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/tamnd/tomo/pkg/provider"
)

// UpdateGolden rewrites the golden files instead of comparing against them. The
// test binary binds it to -update. There is deliberately no bulk regeneration
// target: a golden that changed is a change to what a model sees, so it should
// be looked at one file at a time and explained in the commit message.
var UpdateGolden bool

// Call is one recorded model call, in the shape a golden file stores it. The
// fields are exactly the four that reach the provider, and nothing derived, so
// reading a diff tells you what the model would have seen differently.
type Call struct {
	Step     int                `json:"step"`
	Model    string             `json:"model"`
	System   string             `json:"system"`
	Tools    []provider.Tool    `json:"tools"`
	Messages []provider.Message `json:"messages"`
}

// Golden is the whole recorded conversation for one engine and one script.
type Golden struct {
	Engine string `json:"engine"`
	Note   string `json:"note"`
	Calls  []Call `json:"calls"`
}

// Record turns what a Recorder captured into the document a golden file holds.
func Record(engine, note string, rec *Recorder) Golden {
	g := Golden{Engine: engine, Note: note}
	for i, req := range rec.Requests {
		g.Calls = append(g.Calls, Call{
			Step:     i + 1,
			Model:    req.Model,
			System:   req.System,
			Tools:    req.Tools,
			Messages: req.Messages,
		})
	}
	return g
}

// Compare checks a captured conversation against its golden file, or rewrites
// it under -update. The diff it prints on failure is the call and the field that
// moved, not the whole document, because the whole document is a system prompt
// and nobody reads a 2,000 line diff.
func Compare(t *testing.T, name string, got Golden) {
	t.Helper()
	path := filepath.Join("testdata", name+".json")
	raw, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatalf("%s: marshal: %v", name, err)
	}
	raw = append(raw, '\n')

	if UpdateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatalf("%s: mkdir: %v", name, err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatalf("%s: write: %v", name, err)
		}
		t.Logf("%s: golden rewritten", name)
		return
	}

	wantRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: read golden (run with -update to create it): %v", name, err)
	}
	var want Golden
	if err := json.Unmarshal(wantRaw, &want); err != nil {
		t.Fatalf("%s: parse golden: %v", name, err)
	}
	diffGolden(t, name, want, got)
}

// diffGolden reports the first field of the first call that differs. One report
// per run is enough: the calls after a diverged call are downstream of it and
// listing them all buries the one that matters.
func diffGolden(t *testing.T, name string, want, got Golden) {
	t.Helper()
	if len(want.Calls) != len(got.Calls) {
		t.Fatalf("%s: made %d model calls, golden has %d", name, len(got.Calls), len(want.Calls))
	}
	for i := range want.Calls {
		w, g := want.Calls[i], got.Calls[i]
		if w.Model != g.Model {
			t.Fatalf("%s call %d: model %q, golden %q", name, i+1, g.Model, w.Model)
		}
		if w.System != g.System {
			t.Fatalf("%s call %d: system prompt changed\n%s", name, i+1, firstTextDiff(w.System, g.System))
		}
		if d := diffTools(w.Tools, g.Tools); d != "" {
			t.Fatalf("%s call %d: tool schema changed\n%s", name, i+1, d)
		}
		if d := diffMessages(w.Messages, g.Messages); d != "" {
			t.Fatalf("%s call %d: messages changed\n%s", name, i+1, d)
		}
	}
}

func diffTools(want, got []provider.Tool) string {
	if len(want) != len(got) {
		return "  tool count " + itoa(len(got)) + ", golden " + itoa(len(want)) + "\n" +
			"  golden: " + toolNames(want) + "\n  got:    " + toolNames(got)
	}
	for i := range want {
		if want[i].Name != got[i].Name {
			return "  tool " + itoa(i) + " named " + got[i].Name + ", golden " + want[i].Name
		}
		if want[i].Description != got[i].Description {
			return "  tool " + got[i].Name + " description changed\n" + firstTextDiff(want[i].Description, got[i].Description)
		}
		if !jsonEqual(want[i].Schema, got[i].Schema) {
			return "  tool " + got[i].Name + " schema changed\n  golden: " + string(want[i].Schema) + "\n  got:    " + string(got[i].Schema)
		}
	}
	return ""
}

func diffMessages(want, got []provider.Message) string {
	if len(want) != len(got) {
		return "  message count " + itoa(len(got)) + ", golden " + itoa(len(want))
	}
	for i := range want {
		if want[i].Role != got[i].Role {
			return "  message " + itoa(i) + " role " + string(got[i].Role) + ", golden " + string(want[i].Role)
		}
		if len(want[i].Blocks) != len(got[i].Blocks) {
			return "  message " + itoa(i) + " has " + itoa(len(got[i].Blocks)) + " blocks, golden " + itoa(len(want[i].Blocks))
		}
		for j := range want[i].Blocks {
			wb, gb := want[i].Blocks[j], got[i].Blocks[j]
			if blockEqual(wb, gb) {
				continue
			}
			if wb.Type != gb.Type {
				return "  message " + itoa(i) + " block " + itoa(j) + " type " + string(gb.Type) + ", golden " + string(wb.Type)
			}
			if wb.Text != gb.Text {
				return "  message " + itoa(i) + " block " + itoa(j) + " text changed\n" + firstTextDiff(wb.Text, gb.Text)
			}
			if wb.Content != gb.Content {
				return "  message " + itoa(i) + " block " + itoa(j) + " tool result changed\n" + firstTextDiff(wb.Content, gb.Content)
			}
			return "  message " + itoa(i) + " block " + itoa(j) + " changed\n  golden: " + jsonLine(wb) + "\n  got:    " + jsonLine(gb)
		}
	}
	return ""
}

// firstTextDiff points at the first line that differs, with a little context.
// Printing two multi-kilobyte system prompts side by side is not a diff, it is
// a wall, and the first differing line is almost always the whole story.
func firstTextDiff(want, got string) string {
	wl, gl := splitLines(want), splitLines(got)
	n := len(wl)
	if len(gl) < n {
		n = len(gl)
	}
	for i := 0; i < n; i++ {
		if wl[i] != gl[i] {
			return "  line " + itoa(i+1) + "\n  golden: " + quote(wl[i]) + "\n  got:    " + quote(gl[i])
		}
	}
	if len(wl) != len(gl) {
		return "  " + itoa(len(gl)) + " lines, golden " + itoa(len(wl)) + "; first " + itoa(n) + " identical"
	}
	return "  identical line by line, differs in trailing bytes"
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func quote(s string) string {
	if len(s) > 160 {
		s = s[:160] + "..."
	}
	b, _ := json.Marshal(s)
	return string(b)
}

func jsonLine(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// blockEqual compares two content blocks. Block carries a json.RawMessage, so
// it is not comparable with ==, and the raw input needs to be compared as JSON
// rather than as bytes since key order is not meaningful.
func blockEqual(a, b provider.Block) bool {
	return a.Type == b.Type &&
		a.Text == b.Text &&
		a.MediaType == b.MediaType &&
		a.Data == b.Data &&
		a.ID == b.ID &&
		a.Name == b.Name &&
		a.ToolID == b.ToolID &&
		a.Content == b.Content &&
		a.IsError == b.IsError &&
		jsonEqual(a.Input, b.Input)
}

func jsonEqual(a, b json.RawMessage) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return string(a) == string(b)
	}
	ab, _ := json.Marshal(x)
	bb, _ := json.Marshal(y)
	return string(ab) == string(bb)
}

func toolNames(ts []provider.Tool) string {
	out := ""
	for i, t := range ts {
		if i > 0 {
			out += ", "
		}
		out += t.Name
	}
	if out == "" {
		return "(none)"
	}
	return out
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
