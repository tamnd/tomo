package harness

import (
	"encoding/json"
	"os/exec"
	"path"
	"strings"

	"github.com/tamnd/tomo/pkg/fence"
)

// The signals the governors read. They were spread across four governor.go
// files, three finishguard.go files and two testguard.go files, in copies that
// had drifted a little in each. Where the copies agreed the version here is the
// one they agreed on; where they disagreed the difference is kept as a named
// value a preset selects, so nothing is quietly harmonised into a behaviour no
// engine ever had.

// VerifyMarkers are the command fragments that mark an action as running the
// code to check it: a test runner, a build, a type or lint gate. The governors
// only need to know "this was a check", so a failing one is not mistaken for an
// ordinary command (a grep that found nothing, an ls of a missing path) that
// legitimately exits non-zero.
var VerifyMarkers = []string{
	"pytest", "py.test", "unittest", "tox", "nox",
	"go test", "go build", "go vet", "golangci-lint",
	"npm test", "npm run test", "npm run build", "yarn test", "pnpm test",
	"jest", "vitest", "mocha", "tsc ", "eslint",
	"cargo test", "cargo build", "cargo check", "cargo clippy",
	"make test", "make check", "make ", "ctest", "cmake --build",
	"gradle", "mvn ", "rspec", "phpunit", "rake test",
	"mypy", "ruff", "flake8", "pylint",
}

// CodeVerifyMarkers is the oi engine's list, which adds the two spellings a
// Python code block uses to check itself in process. A shell tool call cannot
// contain them, so they were never in the tool-call list, and adding them to it
// now would change what the tool-call presets count as a check.
var CodeVerifyMarkers = append([]string{"py_compile", "assert "}, VerifyMarkers...)

// verifier returns a check-detector over a marker list. Matching is on a
// lowercased substring, so "cd x && python -m pytest -q tests/foo.py" counts.
func verifier(markers []string) func(string) bool {
	return func(cmd string) bool {
		c := strings.ToLower(cmd)
		for _, m := range markers {
			if strings.Contains(c, m) {
				return true
			}
		}
		return false
	}
}

// shellCommand pulls the command line out of a shell tool's JSON input, so the
// loop can tell a verification run from an ordinary shell call.
func shellCommand(input []byte) string {
	var v struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(input, &v); err != nil {
		return ""
	}
	return v.Command
}

// writtenPath pulls the target file out of a write tool's JSON input. Both
// builtin write tools, edit and write, name it "path", so a turn can count the
// distinct files it has touched without knowing which tool made each write.
// Anything that does not carry a string path yields "", which the caller simply
// does not count, so an unparsable write never inflates the blast-radius signal.
func writtenPath(input []byte) string {
	var v struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(input, &v); err != nil {
		return ""
	}
	return v.Path
}

// dirtyPaths parses `git status --porcelain` output into the set of paths the
// worktree currently reports as changed. A rename reads "old -> new" and the new
// path is the one that counts.
func dirtyPaths(porcelain string) map[string]bool {
	out := map[string]bool{}
	for line := range strings.SplitSeq(porcelain, "\n") {
		if len(line) < 4 {
			continue
		}
		p := strings.TrimSpace(line[3:])
		if i := strings.LastIndex(p, " -> "); i >= 0 {
			p = p[i+len(" -> "):]
		}
		if p != "" {
			out[p] = true
		}
	}
	return out
}

// fileBlockLangs are the fence tags a model uses when it pastes a whole source
// or config file expecting the block to save it. Prose and data-display tags
// (text, markdown, diff, log) are deliberately absent: a model ending on one of
// those is formatting an answer, not attempting a file write.
var fileBlockLangs = map[string]bool{
	"go": true, "rust": true, "rs": true, "c": true, "cc": true, "cpp": true,
	"c++": true, "h": true, "hpp": true, "java": true, "kotlin": true, "kt": true,
	"scala": true, "swift": true, "ts": true, "typescript": true, "tsx": true,
	"js": true, "javascript": true, "jsx": true, "mjs": true, "cjs": true,
	"php": true, "ruby": true, "rb": true, "perl": true, "lua": true, "dart": true,
	"groovy": true, "json": true, "yaml": true, "yml": true, "toml": true,
	"ini": true, "cfg": true, "xml": true, "html": true, "htm": true, "css": true,
	"scss": true, "sql": true, "proto": true, "dockerfile": true, "makefile": true,
	"cmake": true, "gradle": true, "csv": true,
}

// droppedFileBlock reports the language of the first non-runnable block in a
// reply that names a source or config file language. It is consulted only after
// the surface found nothing to run, so a reply that also carried a real python
// or shell block never reaches it, and an announced file pasted alongside a
// heredoc that actually writes it is not flagged.
func droppedFileBlock(all []fence.Block, runnable func(string) bool) (lang string, ok bool) {
	for _, b := range all {
		if runnable(b.Lang) {
			continue
		}
		if fileBlockLangs[b.Lang] && strings.TrimSpace(b.Code) != "" {
			return b.Lang, true
		}
	}
	return "", false
}

// bugReportMarkers are the words that make a task read like a failure report
// rather than a build-me request. The reproduce-first governor needs only a
// coarse signal: a scaffold or feature task should not pay a reproduce round,
// while a task that names a bug, an error, or a failing test should.
var bugReportMarkers = []string{
	"bug", "fix", "fail", "error", "broken", "crash", "traceback",
	"exception", "regression", "incorrect", "wrong output", "expected",
}

func looksLikeBugReport(text string) bool {
	t := strings.ToLower(text)
	for _, m := range bugReportMarkers {
		if strings.Contains(t, m) {
			return true
		}
	}
	return false
}

// looksLikeActing reports whether an assistant reply reads like the model was
// acting on the code, or claiming to, rather than merely answering a question.
// Consulted solely on a turn that ended with nothing to run, so the only cost of
// a false positive is one extra nudge. The marker list is the one oi proved on
// real traces, covering past-tense completion claims, first-person intent,
// invented command output, investigative preamble, and a tool-call skeleton no
// dialect could read.
func looksLikeActing(text string) bool {
	t := strings.ToLower(text)
	for _, m := range actingMarkers {
		if strings.Contains(t, m) {
			return true
		}
	}
	return false
}

var actingMarkers = []string{
	// Past-tense completion claims: the model says the work is already done.
	"has been updated", "have been updated", "has been applied", "have been applied",
	"has been implemented", "have been implemented", "has been modified", "have been modified",
	"the change is applied", "the change is in place", "the edit is applied", "the fix is applied",
	"the minimal change is applied", "the change has been made",
	"i updated", "i edited", "i applied", "i implemented", "i modified", "i changed the",
	"i've updated", "i've edited", "i've applied", "i've implemented", "i've modified",
	"i have updated", "i have edited", "i have applied", "i have implemented",
	"updated `", "edited `", "modified `",
	"implemented the", "applied the fix", "applied the change", "made the change",
	"verified with", "verification passed", "the tests pass", "tests passed",
	"i ran the", "ran the test", "ran the focused", "ran the full", "the full test suite",
	// First-person intent to act on the code, never backed by a runnable block.
	"i'll inspect", "i will inspect", "i'll run", "i will run", "i'll use python",
	"i'll use the", "i'm checking", "i am checking", "i'll locate", "i'll search",
	"i'll verify", "i'll make the", "i'll apply", "i'll edit", "i'll check",
	"i'm locating", "i am locating", "i'll update", "i will update",
	// References to command output that can only exist if something executed.
	"did not produce visible output", "no visible output", "output is unavailable",
	"shell output is unavailable", "produced no output", "stdout in this session",
	"the shell runner", "not display stdout", "output is not displayed",
	// First-person investigative intent in the present tense: only makes sense
	// mid solve, so a reply that ends on it treated the plan as the deliverable.
	"i need to find", "i need to look", "i need to locate", "i need to edit",
	"i need to change", "i need to modify", "i need to check", "i need to open",
	"let me look", "let me find", "let me locate", "let me check", "let me examine",
	"let me search", "let me inspect", "let me open", "let me read",
	"we need to change", "we need to modify", "we need to edit",
	// Exploration preamble: announcing where the solve will begin, then stopping.
	"let me start", "let me begin", "let me explore", "let me first",
	"i'll explore", "i will explore", "i'll start", "i will start",
	"i'll begin", "i will begin", "start by exploring", "begin by exploring",
	// A tool-call skeleton that no dialect and no salvage could read: the model
	// tried to act and the action was lost.
	"<tool_call", "<tool_name", "<parameter name", "<function=",
}

// weakensTests reports whether the git working tree at dir ends the turn having
// weakened a pre-existing test. Two shapes count. First, an existing test edited
// or deleted while no source file changed: the fingerprint of "fixing" a failing
// test by rewriting the test rather than the code under test. Second, an
// existing test whose assertions were cut even though source did change too: the
// subtler dodge where a wrong source change breaks a test and the test is
// quietly weakened to hide the regression. Creating a brand new test file never
// counts, since adding coverage is legitimate, and updating a test in place with
// the same number of assertions does not count either. Anything that is not a
// git repo, or where git is missing, reports false, so the guard never fires on
// a guess.
func weakensTests(dir string) bool {
	if dir == "" {
		return false
	}
	out, err := exec.Command("git", "-C", dir, "status", "--porcelain", "-z").Output()
	if err != nil {
		return false
	}
	var editedTests, deletedTest, sourceChanged bool
	var modifiedTests []string
	for ent := range strings.SplitSeq(string(out), "\x00") {
		// Porcelain -z entries are "XY path"; a bare trailing field is the old
		// name of a rename, which we treat conservatively below.
		if len(ent) < 4 {
			continue
		}
		x, y, p := ent[0], ent[1], ent[3:]
		// A rename or copy could move code in or out of a test path; stay
		// conservative and count it as a source change, never a test edit.
		if x == 'R' || y == 'R' || x == 'C' || y == 'C' {
			sourceChanged = true
			continue
		}
		if isTestPath(p) {
			switch {
			case x == 'D' || y == 'D':
				deletedTest, editedTests = true, true
			case x == 'M' || y == 'M':
				editedTests = true
				modifiedTests = append(modifiedTests, p)
			}
			// Added or untracked test files (A, ??) are new coverage: ignore.
			continue
		}
		sourceChanged = true
	}
	if !editedTests {
		return false
	}
	// Deleting a test, or touching only tests while the code stays unfixed, is
	// always the dodge.
	if deletedTest || !sourceChanged {
		return true
	}
	// Source changed too, so this may be a legitimate update. It is only the
	// dodge if a test now checks strictly less than it did.
	for _, p := range modifiedTests {
		if assertionsDropped(dir, p) {
			return true
		}
	}
	return false
}

// assertionsDropped reports whether the uncommitted diff of the test file at rel
// under dir removes more assertion-bearing lines than it adds, so the test now
// checks less than it did. It is a best-effort read across ecosystems, and a
// genuine in-place update that swaps one expected value for another leaves the
// count unchanged and does not trip it.
func assertionsDropped(dir, rel string) bool {
	out, err := exec.Command("git", "-C", dir, "diff", "--unified=0", "--", rel).Output()
	if err != nil {
		return false
	}
	removed, added := 0, 0
	for line := range strings.SplitSeq(string(out), "\n") {
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case '-':
			if strings.HasPrefix(line, "---") {
				continue
			}
			if isAssertion(line[1:]) {
				removed++
			}
		case '+':
			if strings.HasPrefix(line, "+++") {
				continue
			}
			if isAssertion(line[1:]) {
				added++
			}
		}
	}
	return removed > added
}

// isAssertion reports whether a source line carries a test assertion. It matches
// the keywords the mainstream frameworks share: bare Python assert and the
// unittest/xUnit assertEquals family (all contain "assert"), the expect and
// raises spellings, testify's require, and Go's t.Error / t.Fatal.
func isAssertion(line string) bool {
	s := strings.TrimSpace(line)
	if s == "" {
		return false
	}
	for _, kw := range []string{"assert", "expect(", "raises(", "t.Error", "t.Fatal", "require.", ".should", "verify("} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

// isTestPath recognises a test file by the conventions of the common
// ecosystems: directory names like tests/ or __tests__/, and filename shapes
// like foo_test.go, test_foo.py, foo.spec.ts, foo_spec.rb, FooTest.java.
func isTestPath(p string) bool {
	p = strings.ToLower(path.Clean(strings.ReplaceAll(p, "\\", "/")))
	for seg := range strings.SplitSeq(p, "/") {
		switch seg {
		case "test", "tests", "testing", "__tests__", "spec", "specs":
			return true
		}
	}
	base := path.Base(p)
	switch {
	case strings.HasSuffix(base, "_test.go"),
		strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py"),
		strings.HasSuffix(base, "_test.py"),
		strings.Contains(base, ".test."),
		strings.Contains(base, ".spec."),
		strings.HasSuffix(base, "_spec.rb"),
		strings.HasSuffix(base, "_test.rb"),
		strings.HasSuffix(base, "test.java"),
		strings.HasSuffix(base, "tests.java"):
		return true
	}
	return false
}
