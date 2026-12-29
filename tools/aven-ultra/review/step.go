package review

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

const (
	// endTurn ends the action of a command that started an agent.
	endTurn = " Then end the turn."

	// maxErrors is the count of errors in a row that ends the review of a
	// task.
	maxErrors = 2

	// waitingOutcome is the outcome of a result that the user decides.
	waitingOutcome = "waiting for the user"
)

var (
	// typeText matches a type that an agent gave, which can carry a scope,
	// such as docs(claude).
	typeText = regexp.MustCompile(`^\s*([a-z]+)(\([^)]*\))?!?\s*$`)

	// typedTitle matches a title with a Conventional Commits prefix, such
	// as "fix(scan): a header is accepted".
	typedTitle = regexp.MustCompile(`(?s)^([a-z]+)(\([^)]*\))?!?:\s*(\S)(.*)$`)
)

// setupNext adds the flags of the next command.
func setupNext(fs *flag.FlagSet) func(*run, []string) error {
	reset := fs.Bool("usage-reset", false, "start tasks again after a usage limit stopped a launch. Pass it only"+
		" after an agent on the model of the limit replied")
	signedIn := fs.Bool("signed-in", false, "start tasks again after an expired login stopped a launch. Pass it only"+
		" after the user signed in with /login")

	return func(r *run, _ []string) error {
		return r.change(false, func() error {
			if *reset {
				r.st.UsageLimit = nil
			}

			if *signedIn {
				r.st.ExpiredLogin = nil
			}

			return r.next()
		})
	}
}

// next starts one task per free slot, and each agent that a stop held
// back.
//
// In a new session, [run.statusAction] names the inflight tasks only while
// the state names the earlier session. So while a stop keeps the caller
// from continuing them, the command does not claim the run. Otherwise the
// action of the command names them.
func (r *run) next() error {
	st := r.st

	err := r.sync()
	if err != nil {
		return err
	}

	stop := r.stopAction() != ""
	left := ""

	if st.orphaned() {
		refs := slices.DeleteFunc(st.byPriority(st.inState(stateInflight)), func(ref string) bool {
			return st.Tasks[ref].Stopped
		})
		if len(refs) > 0 {
			left = fmt.Sprintf(
				" Another session started %s. When that session has ended, run `%s step <ref>` for each of them, and"+
					" start the agent that it prints.", strings.Join(refs, ", "), program,
			)
		}
	}

	if !stop || !st.orphaned() {
		st.claim()
	}

	rows, err := r.unheld()
	if err != nil {
		return err
	}

	for _, row := range rows {
		st.Tasks[row.Ref] = newTask(row.Title, row.Priority)
	}

	launched := 0

	if !stop {
		launched, err = r.startAll()
		if err != nil {
			return err
		}
	}

	switch {
	case launched > 0:
		then := st.askAgain()
		if then == "" {
			then = endTurn
		}

		return r.printAction(
			text("Start one agent per AGENT line, and pass each field of its object to the Agent tool" +
				" as it stands." + left + then),
		)

	case left != "" && !stop:
		return r.printAction(func() (string, error) {
			then, err := r.action()

			return strings.TrimSpace(left) + " Then: " + then, err
		})

	default:
		return r.printAction(r.statusAction)
	}
}

// startAll starts each agent that a stop held back and one task per free
// slot. It returns the count of the agents.
func (r *run) startAll() (int, error) {
	st := r.st
	launched := 0

	for _, ref := range st.byPriority(st.stopped()) {
		held, err := r.heldLaunch(ref)
		if err != nil {
			return 0, err
		}

		err = r.printAgent(held)
		if err != nil {
			return 0, err
		}

		st.Tasks[ref].Stopped = false
		launched++
	}

	free := st.Config.Limit - len(st.inState(stateInflight))
	if free <= 0 || st.Paused {
		return launched, nil
	}

	for ref, err := range r.startable() {
		if err != nil {
			return 0, err
		}

		err = r.start(ref)
		if err != nil {
			return 0, err
		}

		launched++
		free--

		if free == 0 {
			break
		}
	}

	return launched, nil
}

// relaunch starts a new launch of a pending or an inflight task.
func (r *run) relaunch(args []string) error {
	return r.change(true, func() error {
		ref, err := r.st.held(args[0])
		if err != nil {
			return err
		}

		state := r.st.Tasks[ref].State

		switch {
		case state != statePending && state != stateInflight:
			return fmt.Errorf(
				"%s is %s. relaunch takes a pending or an inflight task. Run add %s to review a settled task again",
				ref, state, ref,
			)

		case r.st.Paused && state == statePending:
			return fmt.Errorf(
				"the run is paused, and %s is pending. While the run is paused, relaunch takes only an inflight task."+
					" When the user asks to continue the run, run resume", ref,
			)
		}

		if stop := r.stopAction(); stop != "" {
			return fmt.Errorf("%s cannot start yet, so the command changed nothing. %s", ref, stop)
		}

		err = r.start(ref)
		if err != nil {
			return err
		}

		return r.printAction(text(startOne + r.st.askAgain()))
	})
}

// setupStep adds the flags of the step command.
func setupStep(fs *flag.FlagSet) func(*run, []string) error {
	message := optionalFlag(fs, "error", "the error `TEXT` that the notification names, for an output file that holds"+
		" no transcript")

	return func(r *run, args []string) error {
		output := ""
		if len(args) > 1 {
			output = args[1]
		}

		return r.change(true, func() error { return r.step(args[0], output, *message) })
	}
}

// step records how the last agent of a launch ended, and it prints what
// follows.
//
// Without an output file, no notification of the agent exists, such as
// after an interrupted session. The command then records the result only
// when the agent wrote one, and otherwise it prints the same agent again.
func (r *run) step(named, output string, message *string) error {
	ref, err := r.st.held(named)
	if err != nil {
		return err
	}

	t := r.st.Tasks[ref]
	if t.State != stateInflight {
		return fmt.Errorf(
			"%s is %s, and step takes only an inflight task. An earlier command already applied the result of its last"+
				" launch or ended its review, so do not act on the notification", ref, t.State,
		)
	}

	held, err := r.heldLaunch(ref)
	if err != nil {
		return err
	}

	var took launch.Outcome

	if output == "" {
		_, err = held.Finish()
	} else {
		took, err = held.Take(output, message)
	}

	if err != nil {
		return fmt.Errorf("recording the end of the agent: %w", err)
	}

	call, waits := held.Call()
	if !waits {
		value := held.Value()

		return r.apply(ref, &value)
	}

	if took.Ignored != "" {
		r.printf("%s: %s, so the command changed nothing", ref, took.Ignored)

		return r.printAction(r.action)
	}

	if took.Stop != nil {
		r.st.setStop(took.Stop)
	}

	if r.stopAction() != "" {
		t.Stopped = true

		r.printf("%s remains inflight, and it waits for the agent %s", ref, call.Label)

		return r.printAction(r.action)
	}

	t.Stopped = false

	err = r.printAgent(held)
	if err != nil {
		return err
	}

	then := r.st.askAgain()
	if then == "" {
		then = endTurn
	}

	return r.printAction(text(startOne + then))
}

// setStop records the cause that stops the launches of the run.
func (st *state) setStop(stop *launch.Stop) {
	cause := &stopCause{Text: stop.Text, Model: stop.Model}

	if stop.Cause == launch.CauseExpiredLogin {
		st.ExpiredLogin = cause
	} else {
		st.UsageLimit = cause
	}
}

// claim makes the session of the command the holder of the run.
func (st *state) claim() {
	if mine := runs.Session(); mine != "" {
		st.Session = mine
	}
}

// normalize gives an issue a type out of [issueTypes], or no type.
//
// The schema of the result requires the type. An agent can still put the
// type in a Conventional Commits prefix of the title, or a scope in the
// type. The title loses its prefix, and an issue without a valid type
// takes the type of that prefix or drops its scope. An issue that still
// has no valid type loses it, and the orchestrator picks the type when it
// files the task.
func (i *issue) normalize() {
	kind := ""
	if found := typeText.FindStringSubmatch(i.Type); len(found) > 0 && slices.Contains(issueTypes, found[1]) {
		kind = found[1]
	}

	prefix := typedTitle.FindStringSubmatch(strings.TrimSpace(i.Title))
	if len(prefix) > 0 && slices.Contains(issueTypes, prefix[1]) {
		i.Title = strings.ToUpper(prefix[3]) + prefix[4]

		if kind == "" {
			kind = prefix[1]
		}
	}

	i.Type = kind
}

// changes returns the fields of a proposal that differ from the task, and
// it reports whether one does.
func (p *proposal) changes(full *avenTask) (askData, bool) {
	var data askData

	if p == nil || !full.known() {
		return data, false
	}

	if slices.Contains(openStatuses, p.Status) && p.Status != full.Task.Status {
		data.Status = p.Status
	}

	if slices.Contains(priorities, p.Priority) && p.Priority != full.Task.Priority {
		data.Priority = p.Priority
	}

	if p.Project != full.Task.Project {
		data.Project = p.Project
	}

	differs := len(data.proposed()) > 0
	data.Reason = p.Reason

	return data, differs
}

// listFindings returns the findings as the text of a note.
func listFindings(findings []finding) string {
	lines := make([]string, 0, len(findings))
	for n, f := range findings {
		lines = append(lines, fmt.Sprintf(
			"%d. [%s] %s: %s\n   Evidence: %s\n   Fix: %s", n+1, f.Severity, f.Location, f.Problem, f.Evidence, f.Fix,
		))
	}

	return strings.Join(lines, "\n")
}

// raise stores each decision of a result that belongs to the user as an
// ask. questions holds the questions that the user gets.
//
// The asks of this result replace the asks of an earlier launch of the
// task. A result with the unreviewed field comes from a launch that ended
// after its first reviser, before a reviewer ran. Such a launch does not
// check the status, the priority, or the project. So the proposal of the
// earlier review stands when the result does not hold one, whatever its
// status. The proposal also stands when a launch without a proposal ends
// in an error, because the review did not finish.
//
// The unfinished field marks the proposal of a launch that ended in an
// error. The relaunch does not get that proposal, and history.md holds its
// finding as answered, so the relaunch has no reason to propose it again.
// Only a later proposal replaces such an ask.
//
// An agent can write the (Recommended) mark into a label. The ask holds
// the label without the mark, so that an answer matches the label and the
// orchestrator does not add a second mark.
func (r *run) raise(ref string, res *result, questions []question, full *avenTask) error {
	t := r.st.Tasks[ref]
	failed := res.Status == statusError
	data, proposes := res.Proposal.changes(full)

	for _, a := range r.st.openOf(ref, askQuestion, askClose, askProposal) {
		if a.Kind != askProposal || proposes || !res.Unreviewed && !failed && !a.Unfinished {
			a.settle("a later launch replaced the ask")
		}
	}

	for _, q := range questions {
		options := slices.Clone(q.Options)
		for n := range options {
			options[n].Label = plain(options[n].Label)
		}

		r.st.newAsk(askQuestion, ref, askData{Question: q.Question, Header: q.Header, Options: options})

		t.Asked = append(t.Asked, q.Question)
	}

	if res.Status == statusClose && res.Close != nil {
		c := res.Close
		r.st.newAsk(askClose, ref, askData{Kind: c.Kind, Evidence: c.Evidence, DuplicateOf: c.DuplicateOf})
	}

	if proposes {
		r.st.newAsk(askProposal, ref, data).Unfinished = failed
	}

	return r.raiseIssues(ref, res.Issues)
}

// raiseIssues stores each issue that the run does not hold yet as an ask,
// and it writes the description of the issue to a file.
func (r *run) raiseIssues(ref string, issues []issue) error {
	for _, i := range issues {
		if slices.ContainsFunc(r.st.Asks, func(a *ask) bool {
			return a.Kind == askIssue && strings.EqualFold(a.Data.Title, i.Title)
		}) {
			continue
		}

		dir := filepath.Join(r.taskDir(ref), "issues")

		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("listing the issues of the task: %w", err)
		}

		number := 1

		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".md") {
				number++
			}
		}

		file := filepath.Join(dir, fmt.Sprintf("%d.md", number))

		err = writeFile(file, strings.TrimRightFunc(i.Description, unicode.IsSpace)+"\n")
		if err != nil {
			return err
		}

		r.st.newAsk(askIssue, ref, askData{
			Title: i.Title, Type: i.Type, Description: i.Description, Split: i.Split, File: file,
		})

		t := r.st.Tasks[ref]
		t.Reported = append(t.Reported, i.Title)
	}

	return nil
}

// applying is one call of [run.apply].
type applying struct {
	*run

	t    *task
	res  *result
	full *avenTask
	ref  string

	// unsent holds the answers that arrived during the launch.
	unsent []*answer
}

// apply writes the result of a launch into the run and into aven, and it
// prints the result.
//
// A failed aven command ends the command before it changes the state of
// the task, and the next step command applies the result again.
func (r *run) apply(ref string, res *result) error {
	t := r.st.Tasks[ref]

	for n := range res.Issues {
		res.Issues[n].normalize()
	}

	res.Summary = strings.TrimSpace(res.Summary)
	res.Notes = strings.TrimSpace(res.Notes)

	full, err := r.show(ref)
	if err != nil {
		return err
	}

	if !full.known() && res.Status != statusError {
		return unknownTask(ref)
	}

	a := &applying{run: r, ref: ref, t: t, res: res, full: full, unsent: t.unsent()}

	err = a.noteOriginal()
	if err != nil {
		return err
	}

	var outcome string

	if res.Status == statusError {
		outcome, err = a.failure()
	} else {
		outcome, err = a.finished()
	}

	if err != nil {
		return err
	}

	t.Applied = []string{}

	_, err = r.dropWorktree(ref)
	if err != nil {
		return err
	}

	if t.State == stateReviewed {
		err = r.dropScratch(ref)
		if err != nil {
			return err
		}
	}

	r.printf("RESULT %s %s", ref, outcome)

	return r.printAction(r.action)
}

// once runs one aven write of the result one time per launch.
func (a *applying) once(name string, write func() error) error {
	if slices.Contains(a.t.Applied, name) {
		return nil
	}

	err := write()
	if err != nil {
		return err
	}

	a.t.Applied = append(a.t.Applied, name)

	return nil
}

// noteResult writes the note of the result.
func (a *applying) noteResult(text string) error {
	return a.once("note", func() error { return a.note(a.ref, text) })
}

// unmark removes the marker from the task. The task had the marker when
// the launch started.
func (a *applying) unmark() error {
	return a.once("unmark", func() error {
		if !a.t.Marked {
			return nil
		}

		_, err := a.aven("edit", a.ref, "--remove-metadata", marker)

		return err
	})
}

// noteOriginal keeps the description from before the review in a note,
// when the review rewrote it.
func (a *applying) noteOriginal() error {
	if a.t.Snapshot || !a.full.known() {
		return nil
	}

	data, err := os.ReadFile(filepath.Join(a.taskDir(a.ref), "before-description.md"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("reading the original description: %w", err)
	}

	original := strings.TrimSpace(string(data))
	if original == "" || original == strings.TrimSpace(a.full.Description) {
		return nil
	}

	err = a.once("snapshot", func() error {
		return a.note(a.ref, "The review rewrote the description of this task. The description before the review:\n\n"+
			string(data))
	})
	if err != nil {
		return err
	}

	a.t.Snapshot = true

	return nil
}

// handFixes hands each fix of the result to its task.
func (a *applying) handFixes() error {
	for _, f := range a.res.Fixes {
		err := a.once("fix "+f.Ref+" "+f.Problem, func() error { return a.handFix(a.ref, f) })
		if err != nil {
			return err
		}
	}

	return nil
}

// failure applies a launch that ended in an error, and it returns the
// outcome. The run still stores what the finished agents returned.
func (a *applying) failure() (string, error) {
	t, res := a.t, a.res

	// The relaunch waits for the answers to the questions, because its
	// agents do not raise an earlier question again.
	again := len(res.Questions) > 0 || t.Errors+1 < maxErrors

	// The round of the agent that failed. The relaunch repeats that round,
	// because history.md holds the rounds before it.
	reached := max(res.Rounds, t.Round)

	// Whether an agent of the launch changed the task and no reviewer read
	// the change.
	unread := res.Applied || reached > t.Round

	if unread && a.full.known() {
		err := a.unmark()
		if err != nil {
			return "", err
		}
	}

	if res.Applied {
		// The task holds the answers that the launch got, so the next
		// launch does not apply them again.
		t.Answers = a.unsent
	}

	if !again {
		err := a.noteResult(strings.TrimSpace(
			"The review stopped, because two launches in a row ended without a result. " + res.Notes,
		))
		if err != nil {
			return "", err
		}

		err = a.noteAnswers(a.ref)
		if err != nil {
			return "", err
		}
	}

	err := a.raise(a.ref, res, res.Questions, a.full)
	if err != nil {
		return "", err
	}

	err = a.handFixes()
	if err != nil {
		return "", err
	}

	t.Errors++

	for _, answer := range t.Answers {
		answer.Sent = false
	}

	t.Round = reached
	t.Full = t.Full || unread
	t.Passed = t.Passed && !unread && again

	switch {
	case len(res.Questions) > 0:
		t.State = stateWaiting

		return waitingOutcome, nil

	case again:
		t.State = statePending

		return "pending, for one relaunch", nil

	default:
		t.State = stateNoted

		return stateNoted, nil
	}
}

// finished applies the result of a launch that ended without an error, and
// it returns the outcome.
func (a *applying) finished() (string, error) {
	t, res := a.t, a.res

	// The questions that the user gets from this result. A task with one
	// waits, and the launch after the answers also gets each answer that
	// no launch has applied.
	var questions []question

	if res.Status == statusNeedsUser || res.Status == statusUnconverged {
		questions = res.Questions
	}

	// An answer that arrived during the launch needs a launch of its own,
	// so the task does not settle before it.
	again := len(a.unsent) > 0 && len(questions) == 0 &&
		(res.Status == statusApproved || res.Status == statusUnconverged)

	// Fixes from the reviews of other tasks do not undo an approval. The
	// task passes now, and a light launch then applies them.
	passed := res.Status == statusApproved && allFixes(a.unsent)

	var err error

	if passed {
		err = a.pass()
	} else {
		err = a.unmark()
	}

	if err != nil {
		return "", err
	}

	if res.Status == statusUnconverged && !again {
		verdict := strings.TrimSpace("The review did not converge, so the task has open findings. " + res.Notes)

		err = a.noteResult(strings.TrimSpace(verdict + "\n\n" + listFindings(res.Findings)))
		if err != nil {
			return "", err
		}
	}

	err = a.raise(a.ref, res, questions, a.full)
	if err != nil {
		return "", err
	}

	err = a.handFixes()
	if err != nil {
		return "", err
	}

	t.Answers = a.unsent
	t.Errors = 0
	t.Round = max(res.Rounds+1, t.Round)
	t.Full = false
	t.Passed = passed

	switch {
	case again && passed:
		t.State = statePending

		return "pending, for the new fixes", nil

	case again:
		t.State = statePending

		return "pending, for the new answers", nil

	case res.Status == statusApproved:
		t.State = stateReviewed

		return fmt.Sprintf("reviewed %s=%d", marker, t.Count+1), nil

	case res.Status == statusUnconverged && len(questions) == 0:
		t.State = stateNoted

		return "noted, with its open findings", nil

	default:
		t.State = stateWaiting

		return waitingOutcome, nil
	}
}

// pass sets the marker of a task that passed its review, and it writes the
// note. A final review can settle the task with minor findings, and no
// reviser applies them, so the note keeps them.
func (a *applying) pass() error {
	count := a.t.Count + 1

	err := a.once("marker", func() error {
		_, err := a.aven("edit", a.ref, "--metadata", fmt.Sprintf("%s=%d", marker, count))

		return err
	})
	if err != nil {
		return err
	}

	verdict := fmt.Sprintf("Review %d passed.", count)
	if a.res.Unreviewed {
		verdict = fmt.Sprintf("Review %d still stands after the fixes from the reviews of other tasks.", count)
	}

	body := strings.TrimSpace(verdict + " " + a.res.Summary)
	if len(a.res.Findings) > 0 {
		body += "\n\nThe final review left these minor findings open:\n\n" + listFindings(a.res.Findings)
	}

	return a.noteResult(body)
}
