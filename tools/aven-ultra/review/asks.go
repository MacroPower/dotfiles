package review

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

// The labels on which the answer command acts.
const (
	labelCreate   = "Create and review"
	labelSkip     = "Skip"
	labelClose    = "Close"
	labelKeepOpen = "Keep open"
	labelApply    = "Apply"
	labelKeep     = "Keep"
)

const (
	// byClose is the outcome of each ask that a close of its task ends.
	byClose = "the user closed the task"

	// byMove is the outcome of each ask that a move of its task to another
	// project ends.
	byMove = "the task moved to another project"

	// byOrchestrator marks an ask that the orchestrator answered, and
	// byUser marks one whose answer the user overturned.
	byOrchestrator = "orchestrator"
	byUser         = "user"

	// wholeAsks is the most open asks that the caller reads whole at one
	// time. For more of them, each action names the short form of the asks
	// command, because the whole data fills the context of the caller.
	wholeAsks = 10

	// clipLine and clipDescription are the most characters that a clipped
	// text keeps on a line of output and in the view of an issue.
	clipLine        = 80
	clipDescription = 400
)

// recommendedMark matches the mark of a recommended option.
var recommendedMark = regexp.MustCompile(`(?i)\s*\(recommended\)\s*$`)

// plain returns an answer or a label without the mark of a recommended
// option. The orchestrator marks the option that it recommends with
// (Recommended) after the label, and the answer then repeats the mark. An
// agent can write the mark into a label too.
func plain(text string) string {
	return recommendedMark.ReplaceAllString(strings.TrimSpace(text), "")
}

// chosen returns the label that an answer names, or an empty text for the
// user's own words.
func chosen(text string, labels ...string) string {
	for _, label := range labels {
		if strings.EqualFold(plain(text), label) {
			return label
		}
	}

	return ""
}

// optionOf returns the option of a question whose label an answer names,
// or nil.
func optionOf(a *ask, text string) *option {
	n := slices.IndexFunc(a.Data.Options, func(o option) bool {
		return chosen(text, o.Label) != ""
	})
	if n < 0 {
		return nil
	}

	return &a.Data.Options[n]
}

// clip returns a text on one line with at most limit characters.
func clip(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")

	if runes := []rune(text); len(runes) > limit {
		return strings.TrimSpace(string(runes[:limit-3])) + "..."
	}

	return text
}

// quoted returns a text as a JSON string, which fits on one line.
func quoted(text string) string {
	line, err := runs.Encode(text, "")
	if err != nil {
		// A string always has a JSON form.
		return text
	}

	return line
}

// line returns what an ask decides as text that fits on one line.
func (a *ask) line() string {
	switch a.Kind {
	case askIssue:
		if a.Data.Type != "" {
			return quoted(a.Data.Title) + " type=" + a.Data.Type
		}

		return quoted(a.Data.Title)

	case askProposal:
		return a.Data.proposal()
	case askClose:
		return "close as " + a.Data.Kind
	default:
		return quoted(clip(a.Data.Question, clipLine))
	}
}

// The asks command prints each ask as data. The orchestrator writes each
// question of its AskUserQuestion call from that data. It adds what its
// session knows, marks the option that it recommends, and can add options
// of its own. Each view names the ref, the title, and the evidence,
// because the dialog can hide the earlier output of the session.
//
// The options of a Close ask, a proposal, and an issue hold the labels on
// which the answer command acts. Any other answer reaches the orchestrator
// as the user's own words. For a question, the answer command also acts on
// the label of an option with a closes list, and it closes each task of
// that list.
type (
	// askView holds the fields that every view has.
	askView struct {
		ID    string `json:"id"`
		Kind  string `json:"kind"`
		Ref   string `json:"ref"`
		Title string `json:"title"`
	}

	questionView struct {
		askView //nolint:unused // encoding/json reads it

		Question string   `json:"question"`
		Header   string   `json:"header"`
		Options  []option `json:"options"`
	}

	closeView struct {
		askView //nolint:unused // encoding/json reads it

		Close       string       `json:"close"`
		DuplicateOf string       `json:"duplicate_of,omitempty"`
		Evidence    string       `json:"evidence"`
		Options     []optionView `json:"options"`
	}

	proposalView struct {
		askView //nolint:unused // encoding/json reads it

		Proposal string       `json:"proposal"`
		Reason   string       `json:"reason"`
		Options  []optionView `json:"options"`
	}

	issueView struct {
		askView //nolint:unused // encoding/json reads it

		Issue       string       `json:"issue"`
		Type        string       `json:"type"`
		Description string       `json:"description"`
		File        string       `json:"file"`
		Options     []optionView `json:"options"`
		Split       bool         `json:"split"`
	}

	optionView struct {
		Label       string `json:"label"`
		Description string `json:"description"`
	}
)

// view returns an ask as the data from which the orchestrator writes its
// question.
func (st *state) view(a *ask) any {
	d := &a.Data
	base := askView{ID: a.ID, Kind: a.Kind, Ref: a.Ref, Title: st.Tasks[a.Ref].Title}

	switch a.Kind {
	case askQuestion:
		return questionView{askView: base, Question: d.Question, Header: d.Header, Options: viewOptions(d.Options)}
	case askClose:
		return closeView{
			askView:     base,
			Close:       d.Kind,
			DuplicateOf: survivorOf(d.Kind, d.DuplicateOf),
			Evidence:    d.Evidence,
			Options: []optionView{
				{labelClose, "Set the task to " + closeStatuses[d.Kind] + ", and record the evidence in a note."},
				{labelKeepOpen, "Keep the task open. The review continues, and it treats the task as valid."},
			},
		}

	case askProposal:
		return proposalView{
			askView:  base,
			Proposal: d.proposal(),
			Reason:   d.Reason,
			Options: []optionView{
				{labelApply, "Set " + d.proposal() + "."},
				{labelKeep, "Leave the task as it is."},
			},
		}

	default:
		return issueView{
			askView:     base,
			Issue:       d.Title,
			Type:        d.Type,
			Split:       d.Split,
			Description: clip(d.Description, clipDescription),
			File:        d.File,
			Options: []optionView{
				{labelCreate, "File the issue as a new task, and send that task through the review."},
				{labelSkip, "Do not file the issue. A note on the reviewed task records it."},
			},
		}
	}
}

// viewOptions returns the options of a question. The closes of an option
// name only the surviving task of a duplicate.
func viewOptions(options []option) []option {
	views := slices.Clone(options)

	for n, o := range views {
		closes := slices.Clone(o.Closes)
		for m, c := range closes {
			closes[m].DuplicateOf = survivorOf(c.Kind, c.DuplicateOf)
		}

		views[n].Closes = closes
	}

	return views
}

// decision returns the note of a decision of the user.
func decision(format string, args ...any) string {
	return decisionMark + " " + fmt.Sprintf(format, args...)
}

// noteRest writes into a task, as notes, what only the run holds: the
// changes of the review, and each answer that no launch applied. Each
// command that settles a task without the verdict of a review calls
// noteRest before it settles the task. A verdict settles a task only when a
// launch applied each answer, so applying.finished calls only noteChanges.
func (r *run) noteRest(ref string) error {
	err := r.noteChanges(ref)
	if err != nil {
		return err
	}

	return r.noteAnswers(ref)
}

// noteChanges writes the changes of the review into a task as one note.
//
// The review of a task can take several launches, and a task that settled
// can return for another launch. So the changelog waits until the task
// settles, and a changelog that differs replaces the earlier note. A task
// then holds one changelog per run.
func (r *run) noteChanges(ref string) error {
	t := r.st.Tasks[ref]

	if t.Changelog != nil {
		if slices.Equal(t.Changelog.Changes, t.Changes) {
			return nil
		}

		_, err := r.aven("note-delete", ref, t.Changelog.ID)
		if err != nil {
			return err
		}

		t.Changelog = nil
	}

	if len(t.Changes) == 0 {
		return nil
	}

	id, err := r.addNote(ref, changelogMark+"\n\n- "+strings.Join(t.Changes, "\n- "))
	if err != nil {
		return err
	}

	t.Changelog = &changelog{ID: id, Changes: t.Changes}

	return nil
}

// noteAnswers writes into a task, as notes, each of its answers that no
// note records.
//
// The answer command writes each answer of the user into a note when the
// user gives it. The other answers, such as a fix that the review of another
// task handed to this task, exist only in the run until a launch applies
// them. So without this note, a task that settles first loses them. Each
// answer remains in the run, so a later launch of the task still applies it.
func (r *run) noteAnswers(ref string) error {
	for _, a := range r.st.Tasks[ref].Answers {
		if a.Noted {
			continue
		}

		err := r.note(ref, a.Question+"\n\n"+a.Answer)
		if err != nil {
			return err
		}

		a.Noted = true
	}

	return nil
}

// noteOpen writes each open ask that [state.leave] ends into its task as a
// note. The writes can fail, so a caller runs noteOpen before it changes
// the state of the task.
func (r *run) noteOpen(ref string) error {
	for _, a := range r.st.openOf(ref, ownKinds...) {
		err := r.noteUnanswered(a)
		if err != nil {
			return err
		}
	}

	return nil
}

// noteOnce writes a note that follows from the answer to an ask into a
// task.
//
// A later aven write of the command can fail and leave the ask unsettled
// for a second call. So the ask records the ref and the text of each note,
// and the second call does not write the same note again. An option can
// close several tasks with one text, and each of them gets the note.
func (r *run) noteOnce(a *ask, ref, text string) error {
	written := [2]string{ref, text}
	if slices.Contains(a.Notes, written) {
		return nil
	}

	err := r.note(ref, text)
	if err != nil {
		return err
	}

	a.Notes = append(a.Notes, written)

	return nil
}

// noteUnanswered writes a question or a Close ask that ends without an
// answer into its task. The ask records the note, so a second call of a
// command that failed after this write does not write the note again.
func (r *run) noteUnanswered(a *ask) error {
	if a.Noted {
		return nil
	}

	d := &a.Data

	text := decision(
		"the review proposed to close this task as %s, and the user has not decided. %s", d.closeAs(), d.Evidence,
	)

	if a.Kind == askQuestion {
		labels := make([]string, 0, len(d.Options))
		for _, o := range d.Options {
			labels = append(labels, o.Label)
		}

		text = decision(
			"the review asked a question that the user has not answered. %s Options: %s",
			d.Question, strings.Join(labels, "; "),
		)
	}

	err := r.note(a.Ref, text)
	if err != nil {
		return err
	}

	a.Noted = true

	return nil
}

// endedText returns the question of a question or a Close ask, as the
// caller tells it to the user.
func (a *ask) endedText() string {
	if a.Kind == askClose {
		return quoted(fmt.Sprintf("Close this task as %s? %s", a.Data.closeAs(), a.Data.Evidence))
	}

	return quoted(a.Data.Question)
}

// printEnded prints each ask that a command ended without an answer.
func (r *run) printEnded(asks []*ask) {
	for _, a := range asks {
		r.printf("ENDED %s %s %s", a.ID, a.Ref, a.endedText())
	}
}

// warnEnded names each ask that an event outside the run ended without an
// answer.
func (r *run) warnEnded(asks []*ask, event string) {
	for _, a := range asks {
		r.warnf(
			"%s %s, which ends the question %s without an answer. Tell the user: %s",
			a.Ref, event, a.ID, a.endedText(),
		)
	}
}

// handFix hands a fault that the review of ref found in another task to
// that task.
//
// A fault in the text of a task, such as a wrong claim or a stale title,
// takes an edit of that task, not a task of its own. So the user does not
// get a question about it. A task of the run gets the fix in its list of
// answers. The reviser of its next launch applies the fix. A settled task
// returns to pending for that launch, which is light when the task passed
// its review. When the task settles before a launch applies the fix,
// [run.noteAnswers] writes the fix into the task as a note. A closed task,
// a task that moved to another project, or a task outside the run gets the
// fix as a note at once.
func (r *run) handFix(ref string, f fix) error {
	target := strings.ToUpper(strings.TrimSpace(f.Ref))
	handed := &answer{
		Question: fmt.Sprintf("The review of %s found a fault in the text of this task: %s", ref, f.Problem),
		Answer:   "Apply this fix: " + f.Fix,
		From:     ref,
		Problem:  f.Problem,
		Fix:      f.Fix,
	}

	full, err := r.show(target)
	if err != nil {
		return err
	}

	if t := r.st.Tasks[target]; t != nil && t.State != stateClosed && r.movedTo(full) == "" {
		t.Answers = append(t.Answers, handed)

		if t.settled() {
			t.State = statePending
			t.Errors = 0
		}

		r.printf("FIX %s gets the fix from %s in its next launch", target, ref)

		return nil
	}

	if !full.known() {
		r.warnf("the review of %s names %s, which aven does not know: %s", ref, target, f.Problem)

		return nil
	}

	err = r.note(target, handed.Question+"\n\n"+handed.Answer)
	if err != nil {
		return err
	}

	r.printf("FIX %s got the fix from %s as a note", target, ref)

	return nil
}

// decidedClose is a close that the user decided.
type decidedClose struct {
	// ask is the ask whose answer decided the close.
	ask *ask

	// ref is the task that closes. The run might not hold it.
	ref  string
	kind string

	// survivor is the task that remains open after the close of a
	// duplicate.
	survivor string

	// note is the note that the task gets.
	note string
}

// close closes a task that the user decided to close, and ends its review.
// keep holds the asks that the caller settles itself.
//
// The close ends each other ask of the task except its issues. An open
// question can still matter after the close, so close writes it into the
// task as a note and prints it. A Close ask or a proposal decides only a
// field of the closed task, so it ends without a note.
func (r *run) close(c decidedClose, keep ...*ask) error {
	questions := slices.DeleteFunc(r.st.openOf(c.ref, askQuestion), func(a *ask) bool {
		return slices.Contains(keep, a)
	})

	if c.kind == kindDuplicate {
		_, _, err := proc.Try(r.repo, "aven", "related", "add", c.ref, c.survivor)
		if err != nil {
			return err //nolint:wrapcheck // the error names the command
		}
	}

	err := r.noteOnce(c.ask, c.ref, c.note)
	if err != nil {
		return err
	}

	t := r.st.Tasks[c.ref]
	if t != nil {
		err = r.noteRest(c.ref)
		if err != nil {
			return err
		}
	}

	for _, a := range questions {
		err = r.noteUnanswered(a)
		if err != nil {
			return err
		}
	}

	_, err = r.aven("edit", c.ref, "--status", closeStatuses[c.kind])
	if err != nil || t == nil {
		return err
	}

	t.State = stateClosed

	for _, a := range r.st.openOf(c.ref, askQuestion, askClose, askProposal) {
		if !slices.Contains(keep, a) {
			a.settle(byClose)
		}
	}

	r.printEnded(questions)

	return nil
}
