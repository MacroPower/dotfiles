package review

import (
	"fmt"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

const (
	// roleReviewer is the role of each reviewer, and of the challenger
	// that tries to refute a close.
	roleReviewer = "reviewer"

	// roleReviser is the role of each agent that edits the task.
	roleReviser = "reviser"

	// verdictClose is the verdict of a reviewer that proposes a close.
	verdictClose = "close"

	// actionRebutted is the answer of a reviser that proves a finding
	// wrong.
	actionRebutted = "rebutted"

	// maxOptions is the most options that AskUserQuestion takes, and
	// minOptions is the fewest.
	maxOptions = 4
	minOptions = 2

	// unproven says that a reviewer proposed a close without its proof.
	unproven = "A reviewer proposed to close the task and gave no complete proof."
)

// launchInput is the input of [reviewTask].
type launchInput struct {
	Run    string     `json:"run"`
	Repo   string     `json:"repo"`
	Base   string     `json:"base"`
	Task   launchTask `json:"task"`
	Rounds int        `json:"rounds"`
}

// launchTask is the task of a [launchInput].
type launchTask struct {
	// Resume is nil for the first launch of a task that has no fix.
	Resume *resume `json:"resume,omitempty"`

	Ref   string `json:"ref"`
	Title string `json:"title"`

	// Dir is the directory of the task in the run directory.
	Dir string `json:"dir"`

	// Worktree is the throwaway checkout of the base branch.
	Worktree string `json:"wt"`
}

// resume holds what a launch learns from the earlier launches and from
// the reviews of other tasks.
//
// An agent that reads a routed fix or an answer of the orchestrator as an
// answer of the user credits the user with it. Later reviews then quote
// that claim as a decision of the user. So each of the three has a list
// of its own.
type resume struct {
	// Answers holds the answers of the user that no launch has applied.
	Answers []userAnswer `json:"answers"`

	// Orchestrated holds the questions that the orchestrator answered from
	// the context of its session.
	Orchestrated []orchestratorAnswer `json:"orchestrated"`

	// Fixes holds the faults in the text of this task that the reviews of
	// other tasks found and that no launch has applied.
	Fixes []routedFix `json:"fixes"`

	// Asked holds the questions that an earlier launch asked the user, and
	// Reported holds the titles of the issues that an earlier launch
	// reported. No agent raises one again.
	Asked    []string `json:"asked"`
	Reported []string `json:"reported"`

	// Changes lists the changes that the earlier launches made to the task.
	Changes []string `json:"changes,omitempty"`

	// Round is the number of the next round, so the rounds of history.md
	// continue from one launch to the next.
	Round int `json:"round"`

	// Light says whether a review already approved the task and this
	// launch applies only routed fixes to it. The reviser of the fixes
	// then decides whether a reviewer reads the task again.
	Light bool `json:"light"`
}

// userAnswer is a question and the answer of the user.
type userAnswer struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// orchestratorAnswer is a question and the answer of the orchestrator.
type orchestratorAnswer struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
	Reason   string `json:"reason"`
}

// routedFix is a [fix] to the task of a launch.
type routedFix struct {
	// From is the ref of the task whose review found the fault.
	From    string `json:"from"`
	Problem string `json:"problem"`
	Fix     string `json:"fix"`
}

// review is the result of a reviewer.
type review struct {
	Verdict  string        `json:"verdict"`
	Close    closeProposal `json:"close"`
	Findings []finding     `json:"findings"`
	Issues   []issue       `json:"issues"`
	Fixes    []fix         `json:"fixes"`
}

// challenge is the result of a challenger.
type challenge struct {
	Evidence string `json:"evidence"`
	Upheld   bool   `json:"upheld"`
}

// revision is the result of a reviser.
type revision struct {
	Proposal  proposal   `json:"proposal"`
	Summary   string     `json:"summary"`
	Notes     string     `json:"notes"`
	Responses []response `json:"responses"`
	Questions []question `json:"questions"`
	Issues    []issue    `json:"issues"`
	Fixes     []fix      `json:"fixes"`

	// Changes lists the changes of the whole review, not of the round alone.
	Changes []string `json:"changes"`

	GaveUp bool `json:"gave_up"`

	// NeedsReview is the answer of the reviser of a light launch to the
	// question whether the fixes change the work.
	NeedsReview bool `json:"needs_review"`
}

// response is the answer of a reviser to one finding.
type response struct {
	Action string `json:"action"`
	Detail string `json:"detail"`

	// Finding is the number of the finding, which counts from 1.
	Finding int `json:"finding"`
}

// loopState is one replay of [reviewTask].
type loopState struct {
	ask launch.Ask

	resume
	launchInput

	// rebutted holds the rebuttals of the launch as items of a list.
	rebutted []string

	out result
}

// reviewTask is the [launch.Loop] that reviews one task adversarially. It
// loops revision and review until a reviewer has only minor findings or
// none, or the task reaches its cap. Its agents are:
//
//   - A new adversarial reviewer per round.
//   - After a review that proposes to close the task, a challenger that
//     tries to refute the close.
//   - A new reviser per round, which answers each finding in the task.
//   - At the cap, a reviser that applies only exact fixes, and one bounded
//     review.
//
// Before the first round, a reviser applies the answers and the routed
// fixes of the launch. The cap counts from the first round of the launch.
//
// Prompts must not state the cap or say that a round is the last. Agents
// that know the cap rush or soften their work near it.
func reviewTask(input launchInput, ask launch.Ask) (result, error) {
	l := &loopState{ask: ask, launchInput: input, resume: resume{Round: 1}}
	if input.Task.Resume != nil {
		l.resume = *input.Task.Resume
	}

	l.out = result{
		Ref:       input.Task.Ref,
		Title:     input.Task.Title,
		Rounds:    l.Round - 1,
		Questions: []question{},
		Issues:    []issue{},
		Fixes:     []fix{},
		Findings:  []finding{},
		Changes:   l.Changes,
	}

	if len(l.Answers)+len(l.Orchestrated)+len(l.Fixes) > 0 {
		ended, err := l.applyAnswers()
		if err != nil || ended {
			return l.out, err
		}
	}

	last := l.Round + l.Rounds - 1

	for number := l.Round; ; number++ {
		ended, err := l.round(number, number >= last)
		if err != nil || ended {
			return l.out, err
		}
	}
}

// agent is one agent of the loop. Its template gives the assignment and
// the schema of the result.
type agent struct {
	label    string
	role     string
	template string

	// light is set for the reviser of a light launch, whose result has the
	// field needs_review.
	light bool
}

// askAgent asks for an agent and its retry. The result is nil when both
// returned nothing.
func askAgent[T any](l *loopState, a agent, data *promptData) (*T, error) {
	data.loopState = l

	prompt, err := renderPrompt(a.template, data)
	if err != nil {
		return nil, err
	}

	schema, err := renderSchema(a.template, a.light)
	if err != nil {
		return nil, err
	}

	//nolint:wrapcheck // the error names the agent
	return launch.AttemptAs[T](l.ask, launch.Call{Label: a.label, Role: a.role, Prompt: prompt, Schema: schema})
}

// done ends the launch with a status.
func (l *loopState) done(status, notes string, findings []finding) {
	l.out.Status = status
	l.out.Notes = notes

	if findings != nil {
		l.out.Findings = findings
	}
}

// failed ends the launch after an agent and its retry returned nothing.
// The result keeps what the earlier agents returned.
func (l *loopState) failed(who string) {
	l.done(statusError, who+" returned nothing", nil)
}

// settled ends a review whose findings are all minor or none.
func (l *loopState) settled(findings []finding) {
	status := statusApproved
	if len(l.out.Questions) > 0 {
		status = statusNeedsUser
	}

	l.done(status, "", findings)
}

// revised takes what a reviser returns. Its questions replace the open
// questions, because a fix can settle one. Its changes replace the earlier
// list, because an edit can undo a change. AskUserQuestion takes 2 to 4
// options, so revised drops a question with fewer options and the options
// after the fourth one.
func (l *loopState) revised(got *revision) {
	l.out.Summary = got.Summary
	l.out.Changes = nil

	for _, change := range got.Changes {
		// Each change is one item of a list in a note.
		if line := strings.Join(strings.Fields(change), " "); line != "" {
			l.out.Changes = append(l.out.Changes, line)
		}
	}

	l.out.Questions = []question{}

	for _, q := range got.Questions {
		if len(q.Options) >= minOptions {
			q.Options = q.Options[:min(len(q.Options), maxOptions)]
			l.out.Questions = append(l.out.Questions, q)
		}
	}

	if got.Proposal.Status+got.Proposal.Priority+got.Proposal.Project != "" {
		l.out.Proposal = &got.Proposal
	}

	l.out.add(got.Issues, got.Fixes, l.Reported)
}

// applyAnswers runs the reviser that works before the first review. It
// reports whether the launch ended.
func (l *loopState) applyAnswers() (bool, error) {
	got, err := askAgent[revision](l, agent{
		label: "answers " + l.Task.Ref, role: roleReviser, template: "answers.tmpl", light: l.Light,
	}, &promptData{})
	if err != nil {
		return false, err
	}

	if got == nil {
		l.failed("the reviser that applies the answers and the fixes")

		return true, nil
	}

	l.revised(got)

	l.out.Applied = true

	switch {
	case got.GaveUp:
		l.done(statusUnconverged, got.Notes, nil)
	case l.Light && !got.NeedsReview:
		l.settled(nil)
	default:
		return false, nil
	}

	l.out.Unreviewed = true

	return true, nil
}

// review runs a reviewer.
func (l *loopState) review(name string, data *promptData) (*review, error) {
	got, err := askAgent[review](l, agent{
		label: "review " + l.Task.Ref + " " + name, role: roleReviewer, template: "review.tmpl",
	}, data)
	if err != nil || got == nil {
		return nil, err
	}

	l.out.add(got.Issues, got.Fixes, l.Reported)

	return got, nil
}

// challenge asks a challenger to refute the close that a reviewer
// proposes.
func (l *loopState) challenge(name string, proposed *closeProposal) (*challenge, error) {
	return askAgent[challenge](l, agent{
		label: "challenge " + l.Task.Ref + " " + name, role: roleReviewer, template: "challenge.tmpl",
	}, &promptData{Close: proposed})
}

// round runs one round of review and revision, and it reports whether the
// launch ended. The round of the cap also runs the final review.
func (l *loopState) round(number int, capped bool) (bool, error) {
	l.out.Rounds = number
	name := fmt.Sprintf("r%d", number)

	got, err := l.review(name, &promptData{Earlier: number > 1})
	if err != nil {
		return false, err
	}

	if got == nil {
		l.failed(fmt.Sprintf("the reviewer of round %d", number))

		return true, nil
	}

	refuted := got.Verdict == verdictClose

	if refuted {
		ended, err := l.refute(got, name, number)
		if err != nil || ended {
			return ended, err
		}
	}

	if len(got.Findings) == 0 {
		return l.withoutFindings(refuted, capped), nil
	}

	// A round with only minor findings settles after its reviser applies
	// their exact fixes. A refuted close keeps the loop, because the task
	// still lacks a review as a task that remains open.
	minorOnly := !refuted && !serious(got.Findings)

	ended, err := l.revise(got.Findings, number, capped || minorOnly)
	if err != nil || ended {
		return ended, err
	}

	if minorOnly {
		l.settled(nil)

		return true, nil
	}

	if !capped {
		return false, nil
	}

	return true, l.final(got.Findings, number+1)
}

// refute checks the close that a reviewer proposes, and it reports
// whether the launch ended. A close without its proof counts as refuted.
func (l *loopState) refute(got *review, name string, number int) (bool, error) {
	if !got.Close.proven() {
		l.rebutted = append(l.rebutted, "- "+unproven)

		return false, nil
	}

	answer, err := l.challenge(name, &got.Close)
	if err != nil {
		return false, err
	}

	if answer == nil {
		l.failed(fmt.Sprintf("the challenger of round %d", number))

		return true, nil
	}

	if answer.Upheld {
		l.out.Close = &got.Close
		l.done(statusClose, "", nil)

		return true, nil
	}

	l.rebutted = append(l.rebutted, fmt.Sprintf(
		"- A reviewer proposed to close the task as %s: %s\n  Refutation: %s",
		got.Close.As(), got.Close.Evidence, answer.Evidence,
	))

	return false, nil
}

// withoutFindings reports whether the launch ends after a review without
// a finding. After a refuted close, the task still lacks a review as a
// task that remains open, and another round gives it one.
func (l *loopState) withoutFindings(refuted, capped bool) bool {
	switch {
	case !refuted:
		l.settled(nil)
	case capped:
		l.done(statusUnconverged, "A reviewer proposed to close the task, and the proposal did not hold. No"+
			" reviewer has then reviewed the task as one that stays open.", nil)

	default:
		return false
	}

	return true
}

// revise runs the reviser of a round, and it reports whether the launch
// ended. With exact, the reviser applies only the exact fixes.
func (l *loopState) revise(findings []finding, number int, exact bool) (bool, error) {
	got, err := askAgent[revision](l, agent{
		label: fmt.Sprintf("revise %s r%d", l.Task.Ref, number), role: roleReviser, template: "revise.tmpl",
	}, &promptData{Findings: findings, Number: number, Exact: exact})
	if err != nil {
		return false, err
	}

	if got == nil {
		l.failed(fmt.Sprintf("the reviser of round %d", number))

		return true, nil
	}

	l.revised(got)

	if got.GaveUp {
		l.done(statusUnconverged, got.Notes, findings)

		return true, nil
	}

	// The first response to a finding counts.
	answers := map[int]response{}

	for _, answer := range got.Responses {
		if _, ok := answers[answer.Finding]; !ok {
			answers[answer.Finding] = answer
		}
	}

	for n, f := range findings {
		answer := answers[n+1]
		if answer.Action == actionRebutted {
			l.rebutted = append(
				l.rebutted, fmt.Sprintf("- %s: %s\n  Rebuttal: %s", f.Location, f.Problem, answer.Detail),
			)
		}
	}

	return false, nil
}

// final runs the bounded review of the exact fixes at the cap. It then
// settles the task or leaves its findings open. applied holds the findings
// of the last round.
func (l *loopState) final(applied []finding, number int) error {
	l.out.Rounds = number

	got, err := l.review("final", &promptData{Findings: applied, Bounded: true, Earlier: true})
	if err != nil {
		return err
	}

	switch {
	case got == nil:
		l.done(statusUnconverged, "The final reviewer returned nothing, so the findings of the last round stand"+
			" unverified.", applied)

	case got.Verdict == verdictClose && !got.Close.proven():
		l.done(statusUnconverged, unproven, got.Findings)
	case got.Verdict == verdictClose:
		return l.finalClose(got)
	case serious(got.Findings):
		l.done(statusUnconverged, "", got.Findings)
	default:
		l.settled(got.Findings)
	}

	return nil
}

// finalClose checks the close that the final reviewer proposes.
func (l *loopState) finalClose(got *review) error {
	answer, err := l.challenge("final", &got.Close)
	if err != nil {
		return err
	}

	if answer != nil && answer.Upheld {
		l.out.Close = &got.Close
		l.done(statusClose, "", nil)

		return nil
	}

	refutation := "The challenger returned nothing."
	if answer != nil {
		refutation = "A challenger refuted the proposal: " + answer.Evidence
	}

	l.done(statusUnconverged, fmt.Sprintf(
		"The final reviewer proposed to close the task as %s: %s %s", got.Close.As(), got.Close.Evidence, refutation,
	), got.Findings)

	return nil
}
