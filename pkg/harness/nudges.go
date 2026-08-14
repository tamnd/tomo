package harness

import "fmt"

// Every nudge the governors feed back, copied verbatim from the five engines.
// They live here rather than next to the mechanism because they are the part
// that must not drift: a nudge is a prompt, the model reads it, and rewording
// one is a behaviour change however tidy it looks. The golden payload test
// compares these byte for byte against what the engines sent.
//
// Two families, split by what the model was given to act with. A tool-call
// preset says "tool call" and "file" because that is what its model does; a
// code-block preset says "block" and "tree" because it has one primitive and
// observes edits through git. The two wordings are not interchangeable, so both
// are kept.

// The tool-call family: pkg/agent and cx.

const callStallText = "You have spent several rounds repeating tool calls you already made without new progress. " +
	"Stop retrying the same steps. If you already know the fix, make the single edit now and run the tests once to confirm. " +
	"If you are stuck, make your best remaining change, verify it, then end the turn."

const callNoEditText = "You have taken many steps without editing any file. " +
	"Searching, reading, and running commands do not change the code. " +
	"If you have found the cause, make your edit now and run the tests to confirm it. " +
	"If you went into git history to find the fix, stop: when a repository is checked out at a buggy commit the fix is not in its history, so read the code the bug points to and write the fix yourself."

const callChurnText = "You have edited many times without the task converging. " +
	"Writing more scratch scripts to watch the bug, or re-editing the same file over and over, is not making the tests pass. " +
	"Settle on the single fix the issue points to, apply it in one place, and run the project's tests once. " +
	"If they pass, end the turn instead of changing code that already works."

const callSprawlText = "You have edited many different files this turn. " +
	"A bug usually lives in one place, and editing widely often reaches past the fix into code that was working. " +
	"Confirm the change truly needs every file you have touched. " +
	"If it does not, revert the edits that are not the fix and converge on the one file the issue points at, then run the tests once to confirm."

const callTruncationText = "Your previous reply was cut off at the output length limit before you acted. Stop deliberating and take one concrete step now: make a single tool call to move the task forward."

// truncationMark stands in for a reply that hit the ceiling with nothing in it.
// An assistant turn with no blocks cannot be replayed to either wire dialect, so
// the surface substitutes this and the history stays valid.
const truncationMark = "[reply cut off at the output length limit]"

const testWeakenedText = "You are ending the turn having weakened or deleted an existing test. " +
	"If your change made that test fail, the code under test is still wrong, and cutting the test's checks proves nothing: " +
	"restore the test to what it was and fix the source so the original test passes. " +
	"If the behaviour genuinely changed and updating the test reflects that, disregard this and finish."

const callVerifyGreenText = "You are ending the turn, but the last test or build command you ran exited with an error, so a change you made this turn leaves the project failing. " +
	"Do not finish on a red check. Read that failure and fix its cause in the source: a missing import, an undefined name, a syntax error, or a real logic bug are yours to fix, not the test's. " +
	"Then run the same check again, and keep going until it passes. " +
	"If the failure is from parts of the suite that cannot run here (they need a service, a container, or credentials), do not fight them: run only the tests that exercise your change and confirm those are green."

// The code-block family: oi and kata. They share every text below, which is why
// there is one set and not two.

const codeStallText = "You have spent several rounds re-running code blocks you already ran without new progress. " +
	"Stop repeating the same steps. If you already know the fix, write the single edit now and run the test once to confirm. " +
	"If you are stuck, make your best remaining change, verify it, then end the turn."

const codeNoEditText = "You have run many blocks without changing any file. " +
	"Reading, searching, and printing do not change the code. " +
	"If you have found the cause, write your edit now and run the test to confirm it. " +
	"If you went into git history to find the fix, stop: when a repository is checked out at a buggy commit the fix is not in its history, so read the code the bug points to and write the fix yourself."

const codeChurnText = "You have edited the tree many rounds without the task converging. " +
	"Writing more scratch scripts to watch the bug, or re-editing the same file over and over, is not making the test pass. " +
	"Settle on the single fix the issue points to, apply it in one place, and run the project's test once. " +
	"If it passes, end the turn instead of changing code that already works."

const codeSprawlText = "You have changed many different files this turn. " +
	"A bug usually lives in one place, and editing widely often reaches past the fix into code that was working. " +
	"Confirm the change truly needs every file you have touched. " +
	"If it does not, revert the edits that are not the fix and converge on the one file the issue points at, then run the test once to confirm."

// codeRoundsText is kata's alone. It is the whole-turn budget that catches the
// runaway whose every round finds a genuinely new block and a genuinely new
// edit, so no per-signal counter ever trips and nothing asks the model to
// converge before the wall clock does.
const codeRoundsText = "This turn has used a large number of rounds. " +
	"Whatever remains, stop broadening the investigation now: settle on the smallest change that addresses the reported case, apply it, run the one check that exercises it, and end the turn. " +
	"A partial fix that is applied and verified beats a complete plan that never lands."

const codeTruncationText = "Your previous reply was cut off at the length limit. Continue, and if you meant to run code, finish the code block so it can execute."

const codeDroppedBlockText = "You wrote a ```%s block, but only python and shell blocks run in this session, so that block executed nothing and wrote no file. " +
	"Pasting a file's contents in a language fence does not create the file. To create or edit %s, write it from a shell block with a heredoc (for example: cat > path/to/file <<'EOF' … EOF) or from a python block that opens the file and writes it, then run that block and confirm the file is on disk."

const codeNoEditFinishText = "You are ending the turn, but you have not changed any file yet, so the issue is still unresolved. " +
	"Reading the code and describing the fix is not the fix. Write the edit into the source in a runnable block, then run the test that exercises it and confirm it passes."

const codeHallucinatedText = "No code block ran this turn, so nothing you described actually happened: no file was read, edited, or tested, and the working tree is unchanged. " +
	"If a command seemed to produce no output, that is because it never ran. In this session the only thing that acts is a fenced ```python or ```shell block that actually executes. Stop narrating the work as if it were done and emit the real block."

// codePersistText is oi's second firing of the clean-tree guard, for a model
// that took the first nudge and still tries to end a coding turn having written
// nothing. The usual reason a model reaches here twice is that it decided the
// task was impossible without a resource it could not reach: it tried to fetch
// the reference change, clone upstream, or read history the checkout does not
// carry, was refused, and read that refusal as a wall. This names that excuse
// and removes it.
const codePersistText = "You have run out of things to look up, but the fix is still not written. " +
	"You cannot fetch a reference commit, clone upstream, or install anything here, and the checkout carries no history beyond its current commit: that is by design, not a failure, and not a reason to stop. " +
	"The task description and the code already in the working tree are everything you need. " +
	"Do not end the turn empty. Write the change now from the specification in front of you, in a runnable block, then run the smallest test that exercises it."

const codeReproduceText = "You changed code for a reported failure, but no command failed at any point this turn, so you never watched the reported case fail and cannot know your edit addresses it rather than a guess. " +
	"Run the reported case itself now: the failing command, the failing test, or a minimal script that triggers the reported behavior. " +
	"If it fails, fix what it shows and run it again until it passes. If it passes, state that you reproduced it and end the turn."

const codeVerifyGreenText = "You are ending the turn, but the last test or build block you ran exited with an error, so a change you made this turn leaves the project failing. " +
	"Do not finish on a red check. Read that failure and fix its cause in the source: a missing import, an undefined name, a syntax error, or a real logic bug are yours to fix, not the test's. " +
	"Then run the same check again, and keep going until it passes. " +
	"If the failure is from parts of the suite that cannot run here (they need a service, a container, or credentials), do not fight them: run only the tests that exercise your change and confirm those are green."

// mini's format error. It is not a governor nudge in the usual sense, since it
// answers a reply whose shape the surface could not read at all, but it reaches
// the model the same way and so lives here with the rest.

func miniFormatText(found int, cutOff bool) string {
	if cutOff {
		return "Your previous response reached the output token limit before you produced a complete action, so it was cut off. Respond more concisely and provide exactly one action in the required format. If you need to think more, do so briefly."
	}
	return fmt.Sprintf(`Please always provide EXACTLY ONE action in triple backticks, found %d actions.
If you want to end the task, please issue the following command: `+"`echo %s`"+`
without any other command.
Else, please format your response exactly as follows:

<response_example>
Here are some thoughts about why you want to perform the action.

`+"```bash"+`
<action>
`+"```"+`
</response_example>

Note: In rare cases, if you need to reference a similar format in your command, you might have
to proceed in two steps, first writing TRIPLEBACKTICKSBASH, then replacing them with `+"```bash"+`.`, found, MiniFinalMarker)
}

// The thresholds. All five engines set the same numbers for the four shared
// signals, calibrated on the swebench sweep and left exactly where they were:
// the nudge earns one message, the limit ends the turn.
const (
	// stallNudgeAt is consecutive rounds of nothing but already-taken steps
	// before the model is nudged to converge. One new step resets it, so ordinary
	// iteration (read, edit, test, read again) never reaches it.
	stallNudgeAt = 3
	// stallLimit is consecutive all-repeat rounds that end the turn. It sits well
	// above the nudge so the nudge gets a fair chance to break the spin first.
	stallLimit = 6
	// noEditNudgeAt is rounds of investigating without writing before the model
	// is nudged to commit to a change. The first write clears the count.
	noEditNudgeAt = 12
	// noEditLimit ends a turn that has investigated this long and written
	// nothing. It clears the deepest genuine read-before-edit run in the sweep
	// (first edit at round 42) with margin, while catching the git-archaeology
	// runaway that read for 130 rounds and never wrote.
	noEditLimit = 56
	// churnNudgeAt is writes before the model is nudged to stop churning. The
	// healthiest real run in the sweep wrote six files, so this is twice that.
	churnNudgeAt = 12
	// churnLimit ends a turn that has written this much and still not finished.
	churnLimit = 16
	// sprawlNudgeAt is distinct files written before the model is nudged to check
	// its blast radius. There is deliberately no matching limit.
	sprawlNudgeAt = 8
	// roundNudgeAt and roundLimit are kata's whole-turn budget. The soft ceiling
	// sits far above any core-14 run (the longest takes 16 requests) and above
	// the deepest fair swebench investigations, so only a genuine runaway pays
	// it. The hard one is below noEditLimit on purpose: a turn that has taken
	// this many calls without finishing is spending the task's whole budget on
	// one arc.
	roundNudgeAt = 24
	roundLimit   = 48
	// truncationCap is how many times a turn recovers from a reply that hit the
	// output ceiling before it acted.
	truncationCap = 3
	// cleanTreeCap is how many times the clean-tree guard fires. kata stops at
	// one; oi allows a second, firmer one.
	cleanTreeCap = 2
	// formatCap is how many consecutive unreadable replies end a mini run.
	formatCap = 3
)

// The counter each pace governor reads.

func readStall(st *State) int     { return st.Stall }
func readSinceEdit(st *State) int { return st.SinceEdit }
func readWrites(st *State) int    { return st.Writes }
func readFiles(st *State) int     { return st.Files }
func readRounds(st *State) int    { return st.Round }
