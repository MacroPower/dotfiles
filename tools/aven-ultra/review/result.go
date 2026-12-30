package review

import (
	"slices"
	"strings"
)

// The kinds of a proposed close.
const (
	kindFixed     = "fixed"
	kindDuplicate = "duplicate"
	kindInvalid   = "invalid"
	kindWontfix   = "wontfix"
)

// The outcomes of a launch.
const (
	// statusApproved is the status of a task whose review passed.
	statusApproved = "approved"

	// statusNeedsUser is the status of a task with open questions.
	statusNeedsUser = "needs-user"

	// statusClose is the status of a task that should close. The user
	// decides the close.
	statusClose = "close"

	// statusUnconverged is the status of a task that has open findings at
	// the end of the launch.
	statusUnconverged = "unconverged"

	// statusError is the status of a launch in which an agent and its
	// retry returned nothing.
	statusError = "error"
)

// severityMinor is the severity of a fault of form. Minor findings do not
// buy a round of their own.
const severityMinor = "minor"

var (
	// closeKinds lists the kinds of a close in the order of the schemas.
	closeKinds = []string{kindFixed, kindDuplicate, kindInvalid, kindWontfix}

	// issueTypes lists the Conventional Commits types that can label a
	// task. Each issue names one, and the file command puts that label on
	// the task of the issue.
	issueTypes = []string{"feat", "fix", "docs", "refactor", "perf", "test", "build", "ci", "chore"}
)

// result is the outcome of a launch.
type result struct {
	Close *closeProposal `json:"close"`

	// Proposal holds the fields that only the user changes.
	Proposal *proposal `json:"proposal"`

	Ref     string `json:"ref"`
	Status  string `json:"status"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Notes   string `json:"notes"`

	Questions []question `json:"questions"`
	Issues    []issue    `json:"issues"`
	Fixes     []fix      `json:"fixes"`

	// Changes lists each change that the review made to the task, in the
	// launch and in the earlier launches of the run.
	Changes []string `json:"changes,omitempty"`

	// Findings holds the open findings of a task that did not converge,
	// and the minor findings of a final review that settled the task.
	// history.md holds every other finding.
	Findings []finding `json:"findings"`

	// Rounds is the number of the last round that started.
	Rounds int `json:"rounds"`

	// Applied says whether the reviser of the answers and the routed
	// fixes finished. When a later agent then ends the launch in an error,
	// the relaunch does not get the answers again, and it runs a reviewer.
	Applied bool `json:"applied"`

	// Unreviewed marks the result of a launch that ended before a reviewer
	// ran. The note on the task then does not claim another review, and
	// the open proposal of the earlier review stands.
	Unreviewed bool `json:"unreviewed,omitempty"`
}

// question is one question that only the user can answer.
type question struct {
	Header   string   `json:"header"`
	Question string   `json:"question"`
	Options  []option `json:"options"`
}

// option is one answer to a [question].
type option struct {
	Label       string `json:"label"`
	Description string `json:"description"`

	// Closes lists each task that closes when the user picks the option.
	Closes []taskClose `json:"closes,omitempty"`
}

// taskClose is the close of one task by an [option].
type taskClose struct {
	Ref         string `json:"ref"`
	Kind        string `json:"kind"`
	DuplicateOf string `json:"duplicate_of"`
}

// As returns the kind of the close, with the surviving task of a
// duplicate.
func (c taskClose) As() string {
	return closeAs(c.Kind, c.DuplicateOf)
}

// closeProposal is the close that a reviewer proposes for the task under
// review.
type closeProposal struct {
	Kind        string `json:"kind"`
	Evidence    string `json:"evidence"`
	DuplicateOf string `json:"duplicate_of"`
}

// As returns the kind of the close, with the surviving task of a
// duplicate.
func (c closeProposal) As() string {
	return closeAs(c.Kind, c.DuplicateOf)
}

// proven reports whether a close comes with its whole proof. The user
// cannot decide a close without it.
func (c closeProposal) proven() bool {
	return c.Kind != "" && c.Evidence != "" && (c.Kind != kindDuplicate || c.DuplicateOf != "")
}

// survivorOf returns the surviving task of a close, or an empty text. An
// agent can fill duplicateOf for a close of another kind by mistake. Such
// a close has no surviving task.
func survivorOf(kind, duplicateOf string) string {
	if kind != kindDuplicate {
		return ""
	}

	return duplicateOf
}

// closeAs returns the kind of a close, with the surviving task of a
// duplicate.
func closeAs(kind, duplicateOf string) string {
	if survivor := survivorOf(kind, duplicateOf); survivor != "" {
		return kind + " of " + survivor
	}

	return kind
}

// issue is one fault outside the task, or a second change that the task
// holds. The user decides whether it becomes a task of its own.
type issue struct {
	Title       string `json:"title"`
	Type        string `json:"type"`
	Description string `json:"description"`

	// Split is set for a second change of the task.
	Split bool `json:"split"`
}

// fix is one fault in the text of another task, such as a stale title. A
// task whose only work is to edit another task is never worth filing, so
// the step command hands each fix to the review of that task.
type fix struct {
	Ref     string `json:"ref"`
	Problem string `json:"problem"`
	Fix     string `json:"fix"`
}

// finding is one fault of the task under review.
type finding struct {
	Severity string `json:"severity"`
	Location string `json:"location"`
	Problem  string `json:"problem"`
	Evidence string `json:"evidence"`
	Fix      string `json:"fix"`
}

// proposal is a change of the fields that only the user changes. An empty
// field stands for no change.
type proposal struct {
	Status   string `json:"status"`
	Priority string `json:"priority"`
	Project  string `json:"project"`
	Reason   string `json:"reason"`
}

// serious reports whether a finding buys another round.
func serious(findings []finding) bool {
	return slices.ContainsFunc(findings, func(f finding) bool {
		return f.Severity != severityMinor
	})
}

// add adds the issues and the fixes of one agent to the result. The
// prompts ask for new entries only, and add drops an entry that an agent
// repeats. A fix to the task under review belongs in the findings, so add
// drops that too. reported holds the titles of the issues of earlier
// launches.
func (r *result) add(issues []issue, fixes []fix, reported []string) {
	for _, found := range issues {
		if !slices.ContainsFunc(reported, func(title string) bool {
			return strings.EqualFold(title, found.Title)
		}) && !slices.ContainsFunc(r.Issues, func(i issue) bool {
			return strings.EqualFold(i.Title, found.Title)
		}) {
			r.Issues = append(r.Issues, found)
		}
	}

	for _, found := range fixes {
		if !strings.EqualFold(found.Ref, r.Ref) && !slices.ContainsFunc(r.Fixes, func(f fix) bool {
			return strings.EqualFold(f.Ref, found.Ref) && f.Problem == found.Problem
		}) {
			r.Fixes = append(r.Fixes, found)
		}
	}
}
