package closer

import (
	"embed"
	"strings"
	"sync"
	"text/template"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

var (
	// promptFiles holds the templates of the assignments. Each file holds
	// one assignment, or one text that several of them share.
	//
	// These texts have a reason that they do not give:
	//
	//   - landing.tmpl covers a task of several repositories. The change of
	//     the repository of the run can depend on the change of another
	//     repository, such as with a pin to a commit. A commit of the task
	//     branch there reaches a remote only through the merge of its pull
	//     request, because no agent pushes. So the agents keep each such pin
	//     at its old value, and the pull request of the repository of the
	//     run merges last. The orchestrator syncs the task after the other
	//     merges to move each pin.
	//   - regression.tmpl says what a reviewer reports as a regression. At
	//     the cap, one open regression keeps the change from landing. The
	//     task then remains open, and so does each task that waits for it.
	//     So the rule covers only a fault in behavior. A missing test or a
	//     comment fault leaves the base branch no worse, even in code that
	//     the change added. So the change lands, and a follow-up task tracks
	//     the fault. The rule does not say what a regression decides, so the
	//     consequence does not sway the reviewer.
	//   - review.tmpl asks whether the reviewer tested each fix. A task
	//     that does not converge gets a relaunch only for a tested fix. The
	//     text does not say so, so the consequence does not sway the
	//     reviewer.
	//   - repair.tmpl is the reason of that relaunch. The sync agent and the
	//     reviewers after it read the reason, so it must not name a cap.
	//   - sync.tmpl and synced.tmpl serve a branch that failed its landing
	//     and a change whose review left findings open. So they do not say
	//     that a review accepted the change.
	//   - cache.tmpl stops agents that distrust a cached pass and repeat it
	//     with a flag that skips the cache. Tools ran for two thirds of the
	//     time of the agents in one large run, so each repeat makes a run
	//     longer.
	//   - rules.tmpl has each agent start a shell command with a cd. The
	//     shell of an agent starts in the main checkout, and a script that
	//     runs there writes its relative paths into it. The next landing
	//     then stops with the result DIRTY.
	//   - rules.tmpl limits the commands that run at the same time, because
	//     the agents of a run share the memory of the machine. One agent ran
	//     twelve copies of a race test at the same time, and the kernel
	//     killed the services of the user to free memory.
	//   - stored.tmpl keeps the summary and the notes in files, which outlive
	//     a launch that returns no result. An agent takes the step of
	//     store.tmpl right before it commits, so an agent that stops after
	//     its commit leaves text that describes the commit. A fixer that
	//     merges the base branch first commits its fixes and the merge
	//     without a change to the two files, and its last commit takes the
	//     step.
	//   - commit.tmpl does not name a skill, so a skill that changes,
	//     appears, or disappears does not need a change to the file. Each
	//     rule after the search names the effect to avoid, so that it holds
	//     whatever a skill says. A push publishes each commit message, and
	//     the landing rejects a message that holds a task ref.
	//   - bounded.tmpl covers the merge of the fixer, because the reviewer of
	//     the last round read the branch before the fixer merged.
	//   - base-merges.tmpl names the merge commits that history.md must
	//     list. A merge without a name there comes from an attempt that
	//     stopped, so the fixer adapts the change to that merge and reports
	//     it.
	//
	//go:embed prompts/*.tmpl
	promptFiles embed.FS

	// schemaFiles holds the templates of the schemas of the results. A
	// defect is a fault outside the task that an agent found and left
	// unfixed. The implementer and the sync agent return each defect that
	// they found. A fixer and the narrowing agent return only the defects
	// that the result does not list yet.
	//
	//go:embed schemas/*.tmpl
	schemaFiles embed.FS

	loadPrompts = sync.OnceValues(func() (*template.Template, error) {
		return launch.ParseTemplates(promptFiles, "prompts") //nolint:wrapcheck // the error names the file
	})

	loadSchemas = sync.OnceValues(func() (*template.Template, error) {
		return launch.ParseTemplates(schemaFiles, "schemas") //nolint:wrapcheck // the error names the file
	})
)

// promptData is the data of a prompt template and of a schema template.
type promptData struct {
	*loopState

	// Findings holds the findings that a fixer answers, that a bounded
	// review checks, or that remain open at the end of a launch.
	Findings []finding

	// Number is the number of the round.
	Number int

	// Exact limits a fixer to the exact fix of each finding.
	Exact bool

	// Bounded limits a review to Findings, their fixes, and the merge that
	// came with them.
	Bounded bool

	// Afresh asks for a new review of the whole diff after an earlier
	// round. Each full review after the first round sets it.
	Afresh bool
}

// These methods give the templates the facts of the task.

func (d *promptData) Ref() string      { return d.Task.Ref }
func (d *promptData) Title() string    { return d.Task.Title }
func (d *promptData) Dir() string      { return d.Task.Dir }
func (d *promptData) Worktree() string { return d.Task.Worktree }
func (d *promptData) Branch() string   { return d.Task.Branch }

// Proposes reports whether the landings of the run propose pull requests.
func (d *promptData) Proposes() bool { return d.PR }

// Others returns the other repositories that the task changes. A task of
// one repository has none, and its prompts hold no text about other
// repositories.
func (d *promptData) Others() []launchRepo { return d.Task.Repos }

// Message returns the file that holds the message of the change in the
// repository of the run.
func (d *promptData) Message() string { return d.Task.Dir + "/" + messageName("") }

// Messages returns the message file of each repository.
func (d *promptData) Messages() string {
	files := []string{d.Message()}
	for _, other := range d.Task.Repos {
		files = append(files, other.Message)
	}

	return strings.Join(files, ", ")
}

// OtherDiffs returns the commands that print the diffs of the other
// repositories.
func (d *promptData) OtherDiffs() string {
	var diffs strings.Builder

	for _, other := range d.Task.Repos {
		diffs.WriteString(", `cd " + other.Worktree + " && git diff " + other.Base + "...HEAD`")
	}

	return diffs.String()
}

// History returns the path of the file that records each finding with the
// answer of the fixer.
func (d *promptData) History() string { return d.Task.Dir + "/" + historyFile }

// StoredSummary and StoredNotes return the paths of the files that keep
// the summary and the notes of the change from one launch to the next.
func (d *promptData) StoredSummary() string { return d.Task.Dir + "/" + summaryFile }
func (d *promptData) StoredNotes() string   { return d.Task.Dir + "/" + notesFile }

// Current returns the result so far.
func (d *promptData) Current() *result { return &d.out }

// Rebutted returns the rebuttals of the launch.
func (d *promptData) Rebutted() []string { return d.rebutted }

// Merge returns the report of the last fixer on its merge.
func (d *promptData) Merge() string { return d.merge }

// Sync returns the text that says why the branch does not land.
func (d *promptData) Sync() string { return d.Task.Resume.Sync }

// Synced reports whether a sync agent merged the base branch in the
// launch, and Report returns what it reported.
func (d *promptData) Synced() bool { return d.synced != nil }

// Report returns the report of the sync agent.
func (d *promptData) Report() string { return *d.synced }

// Regression returns the rule that says which findings are regressions.
func (d *promptData) Regression() (string, error) {
	return launch.Render(loadPrompts, "regression.tmpl", d) //nolint:wrapcheck // the error names the template
}
