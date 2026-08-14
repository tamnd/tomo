package harness

import (
	_ "embed"
	"strings"
	"text/template"
	"time"
)

// The prompt seam. Five engines each shipped a prompt.go that embedded one
// Markdown template, filled the same five fields, and rendered it, and one of
// them then had four more paragraphs bolted on by string concatenation at the
// call site in cli. That is not five designs, it is one design copied five times
// plus an escape hatch.
//
// A prompt here is an ordered list of sections joined by a blank line. The base
// brief is a section, an optional directive is a section, and a preset that
// wants a different brief swaps the first one instead of forking a package. The
// join is exactly what cli was doing by hand, so an assembled prompt is byte for
// byte what the engine produced.

// Run is what a prompt is rendered against: the parts of a run the prose has to
// name. Everything else in a brief is fixed text and lives in the Markdown.
type Run struct {
	// Now dates the prompt, so a model reasoning about recency has a fixed point
	// rather than its training cutoff.
	Now time.Time
	// Workspace is where the tools and the sandbox are rooted, told to the model
	// so it stops guessing a home directory.
	Workspace string
	// Persona sets a specialist worker's role on top of the shared identity.
	Persona string
	// MemoryIndex and SkillsIndex are the catalogues, not the contents. Topics
	// and skill bodies load on demand, which is what keeps the first request
	// cheap.
	MemoryIndex string
	SkillsIndex string
}

// Section is one paragraph block of a system prompt. Text is a function of the
// run rather than a string so a section can be a template, a constant, or
// something computed, and a section that returns empty is dropped rather than
// leaving a blank gap.
type Section struct {
	Name string
	Text func(Run) string
}

// Prompt is the assembled brief: a named, ordered list of sections.
type Prompt struct {
	Name     string
	Sections []Section
}

// Render joins the non-empty sections with a blank line between them, which is
// the separator cli used when it appended a directive by hand.
func (p Prompt) Render(r Run) string {
	parts := make([]string, 0, len(p.Sections))
	for _, s := range p.Sections {
		if s.Text == nil {
			continue
		}
		if txt := s.Text(r); txt != "" {
			parts = append(parts, txt)
		}
	}
	return strings.Join(parts, "\n\n")
}

// With returns a copy of p with more sections appended. The optional directives
// are opt-in per run, so a caller builds the prompt it wants without any preset
// knowing which combinations exist.
func (p Prompt) With(secs ...Section) Prompt {
	out := Prompt{Name: p.Name, Sections: make([]Section, 0, len(p.Sections)+len(secs))}
	out.Sections = append(out.Sections, p.Sections...)
	out.Sections = append(out.Sections, secs...)
	return out
}

// The five briefs, copied from the engine packages they came from. go:embed
// cannot reach outside its own directory, so the Markdown lives here and a test
// asserts each rendered brief is byte for byte the engine's. The duplicate
// copies go away with the engine packages.

//go:embed prompts/agent.md
var agentBrief string

//go:embed prompts/cx.md
var cxBrief string

//go:embed prompts/cx_offline.md
var cxOfflineBrief string

//go:embed prompts/oi.md
var oiBrief string

//go:embed prompts/kata.md
var kataBrief string

//go:embed prompts/mini.md
var miniBrief string

var briefs = map[string]*template.Template{
	"agent":      template.Must(template.New("agent").Parse(agentBrief)),
	"cx":         template.Must(template.New("cx").Parse(cxBrief)),
	"cx-offline": template.Must(template.New("cx-offline").Parse(cxOfflineBrief)),
	"oi":         template.Must(template.New("oi").Parse(oiBrief)),
	"kata":       template.Must(template.New("kata").Parse(kataBrief)),
}

// briefData is what a brief template interpolates. It is Run with the date
// already formatted and the free-text fields trimmed, which is the shape all
// five engines built before rendering.
type briefData struct {
	Workspace   string
	Persona     string
	Today       string
	MemoryIndex string
	SkillsIndex string
}

// Brief is the base section: a named Markdown template rendered against the run.
func Brief(name string) Section {
	return Section{Name: name, Text: func(r Run) string {
		t, ok := briefs[name]
		if !ok {
			return ""
		}
		var b strings.Builder
		_ = t.Execute(&b, briefData{
			Workspace:   strings.TrimSpace(r.Workspace),
			Persona:     strings.TrimSpace(r.Persona),
			Today:       r.Now.Format("Monday, 2006-01-02"),
			MemoryIndex: r.MemoryIndex,
			SkillsIndex: r.SkillsIndex,
		})
		return b.String()
	}}
}

// MiniBrief is mini's system message, which carries no run state at all: the
// prompt is the whole action grammar and nothing in it depends on the task.
func MiniBrief() Section {
	return Section{Name: "mini", Text: func(Run) string { return miniBrief }}
}

// Fixed makes a constant into a section, which is what the four optional
// directives below are.
func Fixed(name, text string) Section {
	return Section{Name: name, Text: func(Run) string { return text }}
}

// The four optional directives, moved here from the oi package unchanged. They
// were appended to the system string at the call site; they are sections now, so
// a preset composes them the same way it composes the brief.

// VerifyDirective demands an executing check. The base brief already asks for a
// check after each edit, but a model reliably reads "check" as "parse it" and
// ends a round on a file a parser accepts and a runtime error crashes: a syntax
// check passes on code that has never run. This closes that gap by demanding a
// check that actually loads the changed code or runs the touched tests, and by
// naming the weak checks that do not count. It is worded for any language, with
// the check names as examples rather than the whole rule, so it holds up once
// runs span more than Python.
const VerifyDirective = "Verification is not optional, and a check that never runs the code is not verification. " +
	"A parser, compiler, type-checker, or linter that only reads the source proves the code parses, not that it works; it passes on code that errors the moment it runs (a Python `ast.parse` or `py_compile`, a `tsc --noEmit`, a `go vet`, printing \"syntax ok\"). " +
	"Before you stop, execute what you changed in the repository's own language and tooling: load or import the unit you edited and call the changed function on a concrete input from the task, or run the project's own tests for the area you touched. " +
	"If loading it raises, the call errors, or a test fails, that is your bug to fix in this run, not a result to report. " +
	"An edit whose only check was that it parses or compiles is unverified, and while any named test still fails you are not done."

// ReproDirective orients a model toward the reproduction the repro gate
// enforces. The gate is the mechanism; this tells the model what evidence it
// owes before finishing. An earlier version told the model to work
// reproduce-first, "before you change any source"; under a round cap that
// front-loaded the slow exploratory phase and starved the fix, so a run ended
// having written a reproduction but no fix at all (experiment 0074, an empty
// patch that scored strictly worse than the no-directive baseline). The order is
// now agnostic: fix and prove in either order, both required before finishing.
// Two other hard-won details: the test must live in the working directory, not
// /tmp, or a workspace diff cannot see it and the gate cannot bind; and the fix,
// not the test, is what scores, so the model must ship a source change.
const ReproDirective = "You owe two things before you finish, and you may do them in either order: a source fix, and a small focused test that proves it. " +
	"Fix the bug in the project's own source first if that is faster; do not spend your whole budget reproducing before you have changed anything, because the fix is what is graded and an unfixed run scores nothing. " +
	"For the proof, pick one concrete case the issue describes and write it as a short test in a file inside the working directory (not /tmp, or it is invisible to the repository and does not count), separate from the project's own test suite. " +
	"That test must FAIL on the original behavior and PASS after your fix: run it both against the broken state and against your change, so the red-then-green transition is real evidence and not a test that was always green. " +
	"If more than one behavior is reported, add a case for each. The failing-then-passing test is your evidence the fix works, not the fact that the code parses."

// ScopeDirective fights the sprawl-and-regress failure mode measured on
// dynaconf-1225 (experiments 0074, 0075): every arm rewrote 11 to 14 files for a
// fix that lived in two functions, got the logic wrong, and the strongest model
// broke three previously-passing tests in the churn. This holds the model to the
// smallest correct diff and forbids regressions. It pairs with the exec gate,
// which refuses a finish whose only check parsed the source, so the model is
// forced to actually run those existing tests rather than claim it did.
const ScopeDirective = "Make the smallest change that fixes the issue. The graded fix is almost always a few functions in one or two files, not a rewrite: find the specific place the reported behavior is decided and change only that, and if you edited something you did not end up needing, revert it before you finish. " +
	"A large diff across many files is a warning sign you are guessing, not fixing. " +
	"You must not break what already works: before you finish, run the existing tests for the area you touched (the project's own test file for that module, in its own test runner) and confirm every test that passed before your change still passes. " +
	"If your change makes a previously-passing test fail, that regression is your bug to fix or revert in this run, not something to leave behind. A fix that trades one behavior for another is not a fix."

// FocusDirective fights the sprawl-into-exploration failure mode measured on
// dynaconf-1225 at both ends of the model range (experiments 0079, 0080): a
// strong model at maximum reasoning effort and a cheap free model both read the
// issue's long "port these N items" checklist as one wide surface, spent their
// whole round budget reading source and running the existing suite across every
// item, and finished with an empty patch, no source change at all, scoring
// nothing. The reproduction gate cannot save that run: it holds a finish until a
// red-to-green, but a model that never tries to finish and just keeps exploring
// hits the round cap with nothing committed. This forces convergence by landing
// a multi-item issue one item at a time, so every round budget spent leaves at
// least one committed fix behind.
const FocusDirective = "If the issue lists several things to change, they are graded independently, so land them one at a time instead of studying all of them at once. " +
	"Pick the single most concrete item, write its small focused test, make that test pass by editing the source, confirm it is green, and only then move to the next item; do not open every item, read every file, and run the whole suite before you have changed a single line. " +
	"Every stretch of work must leave a committed source change behind: a turn that only read code, inspected functions, and ran the existing tests has produced nothing that can be graded, and if your budget runs out with no source edit you have scored zero no matter how much you understood. " +
	"When in doubt, make the smallest real fix you are sure of now, verify it, and keep it, rather than gathering more context for a bigger change you may never finish. " +
	"Reproduction and understanding serve the fix; they are not a substitute for it, and an unfixed run is a failed run."

// Verify, Repro, Scope and Focus are the four directives as sections, which is
// how a caller opts one in.
func Verify() Section { return Fixed("verify", VerifyDirective) }
func Repro() Section  { return Fixed("repro", ReproDirective) }
func Scope() Section  { return Fixed("scope", ScopeDirective) }
func Focus() Section  { return Fixed("focus", FocusDirective) }

// mini's first user message is a prompt too, but it is a user message, so it
// rides the surface's Open seam rather than the system prompt. The templates
// mirror mini's per-benchmark configs.

//go:embed prompts/mini_instance.md
var miniInstanceTmpl string

//go:embed prompts/mini_swebench.md
var miniSwebenchTmpl string

var miniInstances = map[string]*template.Template{
	"":         template.Must(template.New("mini-instance").Parse(miniInstanceTmpl)),
	"swebench": template.Must(template.New("mini-swebench").Parse(miniSwebenchTmpl)),
}

// MiniInstance renders mini's first user message: the task wrapped in the
// workflow-and-formatting brief, with the machine named so the model picks the
// right flag dialect (the sed -i '' trap on macOS). name picks the template, ""
// being the generic brief and "swebench" the issue-fixing one.
func MiniInstance(name, task, workspace, uname string, darwin bool) string {
	t, ok := miniInstances[name]
	if !ok {
		t = miniInstances[""]
	}
	var b strings.Builder
	_ = t.Execute(&b, struct {
		Task      string
		Workspace string
		Uname     string
		Darwin    bool
	}{task, strings.TrimSpace(workspace), uname, darwin})
	return b.String()
}
