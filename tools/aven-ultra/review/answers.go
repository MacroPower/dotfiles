package review

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

const (
	// batchSize is the most questions of one AskUserQuestion call, and
	// headerSize is the most characters of the header of a question.
	batchSize  = 4
	headerSize = 12

	// ownWords says that an answer is not a label of the command.
	ownWords = " The user answered in their own words, and the command"
)

// setupAsks adds the flags of the asks command.
func setupAsks(fs *flag.FlagSet) func(*run, []string) error {
	short := fs.Bool("short", false, "print one line per ask")

	return func(r *run, args []string) error {
		return r.change(true, func() error { return r.asks(args, *short) })
	}
}

// asks prints every open ask, so the caller can compare them before it
// asks.
//
// The reviews of two tasks can report the same issue, or ask questions
// whose answers conflict. The caller sees each open ask at once, asks one
// question for each group of asks that ask the same thing, and passes each
// answer to every ask of its group.
//
// With short, the command prints one line per ask, so many asks do not
// fill the context of the caller. The caller then reads the whole data of
// the asks of one dialog by their IDs. The batch holds every open ask in
// each form, because the user is answering the whole run.
func (r *run) asks(named []string, short bool) error {
	err := r.sync()
	if err != nil {
		return err
	}

	batch := r.st.open()
	if len(batch) == 0 {
		r.printf("no ask is open")

		return r.printAction(r.action)
	}

	var picked []*ask

	for _, id := range named {
		a, err := r.st.ask(id, askOpen)
		if err != nil {
			return err
		}

		if !slices.Contains(picked, a) {
			picked = append(picked, a)
		}
	}

	if len(picked) == 0 {
		picked = batch
	}

	err = r.retitle()
	if err != nil {
		return err
	}

	r.st.Batch = ids(batch)
	steps := "Follow " + r.skill.Reference("questions.md") + ". "

	if short {
		for _, a := range picked {
			split := ""
			if a.Data.Split {
				split = " split"
			}

			r.printf("%s %s %s %s: %s%s", a.ID, a.Kind, a.Ref, quoted(r.st.Tasks[a.Ref].Title), a.line(), split)
		}

		return r.printAction(
			text(steps + "Group the asks by their lines. Then run `" + program + " asks <id>...` with the" +
				" ids of the asks that the next dialog covers, and take its action."),
		)
	}

	views := make([]any, 0, len(picked))
	for _, a := range picked {
		views = append(views, r.st.view(a))
	}

	data, err := runs.Encode(struct {
		IDs  []string `json:"ids"`
		Asks []any    `json:"asks"`
	}{ids(picked), views}, " ")
	if err != nil {
		return fmt.Errorf("encoding the asks: %w", err)
	}

	r.printf("%s", data)

	return r.printAction(text(steps + fmt.Sprintf(
		"Settle each question of the agents that your session already answers, with `%s answer <id>... '<answer>'"+
			" --orchestrator '<reason>'`. Compare the other asks. Asks that ask the same thing, or whose answers"+
			" conflict, get one question that names each of their tasks and the conflict. Write the questions, and call"+
			" AskUserQuestion with at most %d of them: a header of at most %d characters, and %d to %d options each."+
			" Name the tasks and the evidence in each question. Put the option that you recommend first, with"+
			" (Recommended) after its label. For each question, run `%s answer <id>... '<answer>'` with each ask that it"+
			" covered, and with the label of the chosen option or the text that the user typed. Pass `--asked"+
			" '<question>'` when the question covered several asks or asked something else than its ask. If the user"+
			" dismisses the dialog or asks to stop the questions, run `%s defer`.",
		program, batchSize, headerSize, minOptions, maxOptions, program, program,
	)))
}

// setupAnswer adds the flags of the answer command.
func setupAnswer(fs *flag.FlagSet) func(*run, []string) error {
	reason := cli.Optional(
		fs,
		"orchestrator",
		"answer questions of the agents from the context of the session, for the"+
			" `REASON` given. The note credits the orchestrator, not the user",
	)
	asked := fs.String("asked", "", "the `QUESTION` that the user saw, when it covered several asks or asked something"+
		" else than the ask")

	return func(r *run, args []string) error {
		reply := &reply{run: r, text: plain(args[len(args)-1]), asked: strings.TrimSpace(*asked)}

		if *reason != nil {
			reply.reason = strings.TrimSpace(**reason)
			if reply.reason == "" {
				return fmt.Errorf(
					"%w: --orchestrator takes the reason why the session answers the ask", cli.ErrUsage,
				)
			}
		}

		return r.change(true, func() error { return reply.answer(args[:len(args)-1]) })
	}
}

// reply is one answer to the asks that its question covered.
type reply struct {
	*run

	// text is the answer.
	text string

	// asked is the question that the user saw. It is empty when the user
	// saw the question of the ask.
	asked string

	// reason says why the orchestrator answered from the context of its
	// session. It is empty for an answer of the user.
	reason string

	picked []*ask

	// extra holds what the action adds for the caller.
	extra []string
}

// seen returns the sentence that names the question that the user saw.
func (p *reply) seen() string {
	if p.asked == "" {
		return ""
	}

	return " The user saw the question: " + p.asked
}

// more adds a text to the action, if the action does not hold it yet.
func (p *reply) more(text string) {
	if text != "" && !slices.Contains(p.extra, text) {
		p.extra = append(p.extra, text)
	}
}

// answer applies one answer to each ask that its question covered.
//
// One question of the dialog can cover several asks, such as the same
// issue that the reviews of two tasks reported, or two questions whose
// answers conflict. Each ask gets the same answer, and each task records
// the decision in a note of its own.
//
// With a reason, the orchestrator answers questions of the agents from the
// context of its session, and the notes credit the orchestrator. Without
// it, the answer can also name an ask that the orchestrator settled, and
// the answer of the user then replaces the answer of the orchestrator.
//
// The label of an option with a closes list also closes each task of that
// list. The orchestrator cannot give such an answer, because only the user
// closes a task. When a close or a move to another project ends other
// questions of a task, the action tells the orchestrator to report them to
// the user.
func (p *reply) answer(named []string) error {
	err := p.pick(named)
	if err != nil {
		return err
	}

	closes, err := p.checkCloses()
	if err != nil {
		return err
	}

	others := slices.DeleteFunc(p.st.find("", ownKinds, askOpen), func(a *ask) bool {
		return slices.Contains(p.picked, a)
	})

	// The closes come before the answers, because a write that fails must
	// leave each ask open for a second call.
	err = p.closeAll(closes)
	if err != nil {
		return err
	}

	for _, a := range p.picked {
		how := ""
		if p.reason != "" {
			how = " by the orchestrator"
		} else if a.State == askSettled {
			how = " again by the user"
		}

		err = p.apply(a)
		if err != nil {
			return err
		}

		p.printf("ANSWER %s %s%s", a.ID, a.State, how)
	}

	p.report(others)

	return p.printAction(func() (string, error) {
		then, err := p.batchAction()

		extra := strings.TrimSpace(strings.Join(p.extra, ""))
		if extra != "" {
			then = extra + " Then: " + then
		}

		return then, err
	})
}

// pick finds the asks of the answer, and it checks that the answer fits
// them.
func (p *reply) pick(named []string) error {
	if p.reason != "" && p.asked != "" {
		return fmt.Errorf(
			"%w: --asked names the question that the user saw, and --orchestrator answers an ask that the user did not"+
				" see. Pass one of them", cli.ErrUsage,
		)
	}

	kinds := map[string]bool{}

	for _, id := range named {
		a, err := p.st.ask(id, askOpen, askSettled)
		if err != nil {
			return err
		}

		if a.State == askSettled && (a.By != byOrchestrator || p.reason != "") {
			return fmt.Errorf(
				"the ask %s is settled, not open. answer takes a settled ask only for the user's answer to an ask that"+
					" the orchestrator settled", a.ID,
			)
		}

		if slices.Contains(p.picked, a) {
			return fmt.Errorf("the answer names the ask %s twice", a.ID)
		}

		p.picked = append(p.picked, a)
		kinds[a.Kind] = true
	}

	for _, a := range p.picked {
		if p.reason != "" && a.Kind != askQuestion {
			return fmt.Errorf(
				"the orchestrator answers only questions of the agents, and an ask of the kind %s needs the user. Ask the user",
				a.Kind,
			)
		}
	}

	if len(kinds) > 1 {
		return fmt.Errorf(
			"one answer takes asks of one kind, and these asks are of the kinds %s. Run answer for each kind with the"+
				" label or the text that fits it", strings.Join(slices.Sorted(maps.Keys(kinds)), ", "),
		)
	}

	if p.text == "" {
		return errors.New("the answer is empty. To end an ask without an answer, run defer")
	}

	return nil
}

// checkCloses returns the closes of the options that the answer names. It
// checks each close before the first write, so that a refused answer
// closes no task.
func (p *reply) checkCloses() ([]decidedClose, error) {
	switch p.picked[0].Kind {
	case askClose:
		if chosen(p.text, labelClose) == "" {
			return nil, nil
		}

		refs := make([]string, 0, len(p.picked))
		for _, a := range p.picked {
			refs = append(refs, a.Ref)
		}

		for _, a := range p.picked {
			if a.Data.Kind != kindDuplicate {
				continue
			}

			err := p.checkSurvivor(a, a.Ref, a.Data.DuplicateOf, refs, "Answer `"+labelKeepOpen+"` instead")
			if err != nil {
				return nil, err
			}
		}

		return nil, nil

	case askQuestion:
		return p.optionCloses()
	default:
		return nil, nil
	}
}

// optionCloses returns the closes of the options that the answer names, in
// the order of the options. A duplicate without a surviving task of its
// own is a duplicate of the task under review. optionCloses leaves out a
// task that is not open.
func (p *reply) optionCloses() ([]decidedClose, error) {
	var (
		found []decidedClose
		refs  []string
	)

	for _, a := range p.picked {
		picked := optionOf(a, p.text)
		if picked == nil {
			continue
		}

		if p.reason != "" && len(picked.Closes) > 0 {
			return nil, fmt.Errorf(
				"the option `%s` closes a task, and only the user closes a task. Ask the user", p.text,
			)
		}

		for _, c := range picked.Closes {
			full, err := p.show(strings.TrimSpace(c.Ref))
			if err != nil {
				return nil, err
			}

			if !full.open() {
				p.warnf("the answer closes %s, which is not an open task of aven", c.Ref)

				continue
			}

			if slices.Contains(refs, full.Task.Ref) {
				continue
			}

			survivor := strings.TrimSpace(c.DuplicateOf)
			if survivor == "" {
				survivor = a.Ref
			}

			refs = append(refs, full.Task.Ref)
			found = append(found, decidedClose{
				ask:      a,
				ref:      full.Task.Ref,
				kind:     c.Kind,
				survivor: survivor,
				note:     p.closeNote(a, picked, c.Kind, survivor),
			})
		}
	}

	for _, c := range found {
		if c.kind != kindDuplicate {
			continue
		}

		err := p.checkSurvivor(c.ask, c.ref, c.survivor, refs, "Ask the user for another option")
		if err != nil {
			return nil, err
		}
	}

	return found, nil
}

// closeNote returns the note of a task that the option of a question
// closes.
func (p *reply) closeNote(a *ask, picked *option, kind, survivor string) string {
	described := ""
	if picked.Description != "" {
		described = ": " + picked.Description
	}

	return decision(
		"the user closed this task as %s. The review of %s asked: %s%s The user answered: %s%s",
		closeAs(kind, survivor), a.Ref, a.Data.Question, p.seen(), picked.Label, described,
	)
}

// checkSurvivor refuses the close of a duplicate whose surviving task does
// not remain open. closing holds the ref of each task that the answer
// closes, and instead says what the caller does in place of the answer.
func (p *reply) checkSurvivor(a *ask, ref, survivor string, closing []string, instead string) error {
	full, err := p.show(survivor)
	if err != nil {
		return err
	}

	if full.open() && !slices.Contains(closing, full.Task.Ref) {
		return nil
	}

	return fmt.Errorf(
		"%s is a duplicate of %s, and %s is not an open task that this answer keeps. Closing both loses the issue. %s,"+
			" or run defer %s", ref, survivor, survivor, instead, a.ID,
	)
}

// closeAll closes the tasks of [reply.optionCloses]. A close also ends the
// review of an inflight task, whose agent can still run.
func (p *reply) closeAll(closes []decidedClose) error {
	if p.picked[0].Kind != askQuestion || p.reason != "" {
		return nil
	}

	var extra strings.Builder

	closed := make([]string, 0, len(closes))

	for _, c := range closes {
		t := p.st.Tasks[c.ref]
		inflight := t != nil && t.State == stateInflight

		err := p.close(c, p.picked...)
		if err != nil {
			return err
		}

		closed = append(closed, c.ref)
		p.printf("CLOSE %s %s", c.ref, closeStatuses[c.kind])

		if inflight {
			end, err := p.endLaunch(c.ref, "the task is closed")
			if err != nil {
				return err
			}

			extra.WriteString(end)
		}
	}

	p.more(extra.String() + p.unread(closed))

	return nil
}

// unread returns the action for an answer that is not the label of an
// option, although an option closes a task. An answer in other words can
// still decide a close, and only the orchestrator can read it.
func (p *reply) unread(closed []string) string {
	var refs []string

	for _, a := range p.picked {
		if optionOf(a, p.text) != nil {
			continue
		}

		for _, o := range a.Data.Options {
			for _, c := range o.Closes {
				ref := strings.ToUpper(strings.TrimSpace(c.Ref))
				if !slices.Contains(closed, ref) && !slices.Contains(refs, ref) {
					refs = append(refs, ref)
				}
			}
		}
	}

	if len(refs) == 0 {
		return ""
	}

	slices.Sort(refs)

	return fmt.Sprintf(
		" An option of the question closes %s, and the answer is not the label of an option, so the command closed no"+
			" such task. When the user decided to close one, close it as %s says.",
		strings.Join(refs, ", "), p.skill.Reference("questions.md"),
	)
}

// apply applies the answer to one ask. An open ask gets the answer. An ask
// that the orchestrator settled gets the answer of the user in place of
// the answer of the orchestrator.
func (p *reply) apply(a *ask) error {
	text := p.text

	if a.Kind == askQuestion {
		// The note names the option as the agents wrote it, whatever the
		// case of the answer.
		if picked := optionOf(a, text); picked != nil {
			text = picked.Label
		}
	}

	switch {
	case a.State == askSettled:
		return p.overturn(a, text)
	case a.Kind == askQuestion:
		return p.answerQuestion(a, text)
	case a.Kind == askClose:
		return p.answerClose(a)
	case a.Kind == askProposal:
		return p.answerProposal(a)
	default:
		return p.answerIssue(a)
	}
}

// overturn replaces an answer that the orchestrator gave with the answer
// of the user.
//
// The orchestrator lists each ask that it settled, and the user can answer
// one of them again. The note of the user overturns the note of the
// orchestrator, and the next launch of the task applies the answer of the
// user. A launch that already applied the answer of the orchestrator
// settled the task, so the task returns to pending. A task that moved to
// another project does not return, and the note holds the answer for its
// next reader.
func (p *reply) overturn(a *ask, text string) error {
	asked, earlier := a.Data.Question, a.Outcome

	err := p.note(a.Ref, decision(
		"the review asked: %s%s The orchestrator of the review had answered: %s The user overturned that answer, and"+
			" answered: %s", asked, p.seen(), earlier, text,
	))
	if err != nil {
		return err
	}

	t := p.st.Tasks[a.Ref]

	// The answer of the orchestrator leaves the next launch when no launch
	// sent it yet.
	t.Answers = append(slices.DeleteFunc(t.Answers, func(x *answer) bool {
		return !x.Sent && x.Reason != "" && x.Question == asked
	}), &answer{
		Question: asked + p.seen(),
		Answer:   fmt.Sprintf("%s (The user overturned the earlier answer of the orchestrator: %s)", text, earlier),
		Noted:    true,
	})

	a.Outcome = text
	a.By = byUser
	a.Reason = ""

	if !t.settled() || t.State == stateClosed {
		return nil
	}

	full, err := p.show(a.Ref)
	if err != nil {
		return err
	}

	if project := p.movedTo(full); project != "" {
		p.more(fmt.Sprintf(
			" %s moved to the project %s, so this run does not review it again. A note on the task holds the answer.",
			a.Ref, project,
		))

		return nil
	}

	t.State = statePending
	t.Errors = 0

	return nil
}

// answerQuestion records the answer to a question of the agents.
func (p *reply) answerQuestion(a *ask, text string) error {
	asked := a.Data.Question
	given := &answer{Question: asked + p.seen(), Answer: text, Reason: p.reason, Noted: true}
	note := decision("the review asked: %s The user answered: %s", given.Question, text)

	if p.reason != "" {
		note = fmt.Sprintf(
			"%s the review asked: %s The orchestrator of the review answered from the context of its session, and the"+
				" user did not see the question. The answer: %s The reason: %s", orchestratorMark, asked, text, p.reason,
		)
	}

	err := p.note(a.Ref, note)
	if err != nil {
		return err
	}

	t := p.st.Tasks[a.Ref]
	t.Answers = append(t.Answers, given)

	a.settle(text)

	if p.reason != "" {
		a.By, a.Reason = byOrchestrator, p.reason
	}

	p.st.release(a.Ref)

	return nil
}

// answerClose closes the task of a Close ask, or it sends the task through
// the review again.
func (p *reply) answerClose(a *ask) error {
	d := &a.Data

	if chosen(p.text, labelClose) != "" {
		err := p.close(decidedClose{
			ask: a, ref: a.Ref, kind: d.Kind, survivor: d.DuplicateOf,
			note: decision("the user closed this task as %s. %s%s", d.closeAs(), d.Evidence, p.seen()),
		})
		if err != nil {
			return err
		}

		a.settle(p.text)

		return nil
	}

	proposed := fmt.Sprintf("review proposed to close this task as %s. %s%s", d.closeAs(), d.Evidence, p.seen())

	err := p.note(a.Ref, decision("the %s The user answered: %s", proposed, p.text))
	if err != nil {
		return err
	}

	t := p.st.Tasks[a.Ref]
	// The launch that proposed the close did not review the task as one
	// that remains open, so the next launch gets the full count of rounds.
	t.Answers = append(t.Answers, &answer{Question: "The " + proposed, Answer: p.text, Noted: true, Full: true})

	a.settle(p.text)
	p.st.release(a.Ref)

	if chosen(p.text, labelKeepOpen) == "" {
		p.more(
			ownWords + " kept " + a.Ref + " open for another review. When the answer asks for more, such as a close" +
				" of another kind, act on it yourself.",
		)
	}

	return nil
}

// answerProposal sets the fields of a proposal, or it leaves the task as
// it is. A move to another project also ends the review of an inflight
// task, whose agent can still run.
func (p *reply) answerProposal(a *ask) error {
	d := &a.Data

	if chosen(p.text, labelApply) == "" {
		err := p.note(a.Ref, decision(
			"the review proposed %s. %s%s The user kept the task as it is, with the answer: %s",
			d.proposal(), d.Reason, p.seen(), p.text,
		))
		if err != nil {
			return err
		}

		if chosen(p.text, labelKeep) == "" {
			p.more(ownWords + " changed no field of " + a.Ref + ". Act on that answer yourself.")
		}

		a.settle(p.text)

		return nil
	}

	err := p.noteOnce(a, a.Ref, decision("the user set %s. %s%s", d.proposal(), d.Reason, p.seen()))
	if err != nil {
		return err
	}

	t := p.st.Tasks[a.Ref]
	moves := d.Project != "" && !t.settled()

	if moves {
		// The ref changes with the project, so the notes reach the task
		// before the move.
		err = p.noteRest(a.Ref)
		if err != nil {
			return err
		}

		err = p.noteOpen(a.Ref)
		if err != nil {
			return err
		}
	}

	args := []string{"edit", a.Ref}
	for _, field := range d.proposed() {
		args = append(args, "--"+field[0], field[1])
	}

	_, err = p.aven(args...)
	if err != nil {
		return err
	}

	if moves {
		inflight := t.State == stateInflight
		t.State = stateNoted

		p.printEnded(p.st.leave(a.Ref, byMove))

		end := ""

		if inflight {
			end, err = p.endLaunch(a.Ref, "this run stopped its review")
			if err != nil {
				return err
			}
		}

		p.more(fmt.Sprintf(
			" %s moved to the project %s, so this run stops its review. A run in that project reviews it.%s",
			a.Ref, d.Project, end,
		))
	}

	a.settle(p.text)

	return nil
}

// answerIssue accepts an issue, or it records that the user did not file
// it.
func (p *reply) answerIssue(a *ask) error {
	if chosen(p.text, labelCreate) != "" {
		a.State = askAccepted

		return nil
	}

	d := &a.Data

	err := p.note(a.Ref, decision(
		"the review reported \"%s\".%s The user chose not to file it, with the answer: %s\n\n%s",
		d.Title, p.seen(), p.text, d.Description,
	))
	if err != nil {
		return err
	}

	a.settle(p.text)

	if chosen(p.text, labelSkip) == "" {
		p.more(ownWords + " did not file \"" + d.Title + "\". Act on that answer yourself.")
	}

	return nil
}

// report adds to the action what the caller tells the user or does next.
// others holds the asks that were open before the answer and that the
// answer does not name.
func (p *reply) report(others []*ask) {
	// A close ends the Close ask of its task without a report, as
	// [run.close] says.
	ended := func(how string, kinds ...string) []*ask {
		return slices.DeleteFunc(slices.Clone(others), func(a *ask) bool {
			return a.Outcome != how || !slices.Contains(kinds, a.Kind)
		})
	}

	if lost := ended(byClose, askQuestion); len(lost) > 0 {
		p.more(" " + p.endedAction(lost, "close"))
	}

	if lost := ended(byMove, ownKinds...); len(lost) > 0 {
		p.more(" " + p.endedAction(lost, "move"))
	}

	if p.reason != "" {
		p.more(
			" In your next message to the user, list each ask that you settled, with its id, its task, your answer," +
				" and your reason. The user can overturn one, and you then pass the user's answer with `" + program +
				" answer <id> '<answer>'`.",
		)
	}

	accepted := slices.DeleteFunc(slices.Clone(p.picked), func(a *ask) bool { return a.State != askAccepted })
	if len(accepted) > 0 {
		p.more(p.fileAction(accepted))
	}
}

// fileAction returns the action that files the issue asks that one answer
// accepted.
func (r *run) fileAction(accepted []*ask) string {
	var titles, untyped []string

	for _, a := range accepted {
		titles = append(titles, quoted(a.Data.Title))

		if a.Data.Type == "" {
			untyped = append(untyped, a.ID)
		}
	}

	file := fmt.Sprintf("`%s file %s`", program, strings.Join(ids(accepted), " "))
	steps := " Then file the issue with " + file + "."

	if len(accepted) > 1 {
		steps = " Then file one task for each issue with " + file + ". When several of the asks report one issue, file" +
			" one task for them with `" + program + " file <id>... --merge`, and leave them out of the other command."
	}

	if len(untyped) > 0 {
		steps += " The agents did not give a type for " + strings.Join(untyped, ", ") + ", so pass --type with its" +
			" Conventional Commits type."
	}

	return fmt.Sprintf(
		" Search the open tasks for a duplicate of %s.%s %s gives the steps.",
		strings.Join(titles, ", "), steps, r.skill.Reference("issues.md"),
	)
}

// endedAction returns the action after an event, such as a close, ended
// asks without an answer.
func (r *run) endedAction(asks []*ask, event string) string {
	return fmt.Sprintf(
		"The %s ended %s without an answer. Tell the user the question of each ENDED line. When the user already"+
			" answered it in this dialog, do not run `%s answer` for it, but write the answer into its task with `aven"+
			" note`, and do what the answer asks. When it still matters, ask the user. %s gives the steps.",
		event, strings.Join(ids(asks), ", "), program, r.skill.Reference("questions.md"),
	)
}

// deferAsks ends open asks and accepted issues without an answer.
func (r *run) deferAsks(named []string) error {
	return r.change(true, func() error {
		picked := r.st.find("", nil, unsettledAsks...)

		if len(named) > 0 {
			picked = nil
		}

		for _, id := range named {
			a, err := r.st.ask(id, unsettledAsks...)
			if err != nil {
				return err
			}

			if !slices.Contains(picked, a) {
				picked = append(picked, a)
			}
		}

		err := r.checkUnfinished(picked, "")
		if err != nil {
			return err
		}

		for _, a := range picked {
			err = r.noteDeferred(a)
			if err != nil {
				return err
			}

			a.settle("deferred")
			r.printf("deferred %s", a.ID)
		}

		for _, ref := range r.st.inState(stateWaiting) {
			if len(r.st.openOf(ref, ownKinds...)) > 0 {
				continue
			}

			err = r.noteRest(ref)
			if err != nil {
				return err
			}

			r.st.Tasks[ref].State = stateNoted
			r.printf("noted %s", ref)
		}

		return r.printAction(r.batchAction)
	})
}

// noteDeferred writes an ask that the user deferred into its task.
func (r *run) noteDeferred(a *ask) error {
	d := &a.Data

	switch {
	case a.Kind == askQuestion || a.Kind == askClose:
		return r.noteUnanswered(a)
	case a.Kind == askProposal:
		return r.note(a.Ref, decision(
			"the review proposed %s, and the user has not decided. %s", d.proposal(), d.Reason,
		))

	case a.State == askAccepted:
		return r.note(a.Ref, decision(
			"the review reported \"%s\", and the user accepted the issue for a task of its own. The run ended the"+
				" question before anyone filed that task.\n\n%s", d.Title, d.Description,
		))

	default:
		return r.note(a.Ref, decision(
			"the review reported \"%s\", and the user has not decided whether to file it.\n\n%s",
			d.Title,
			d.Description,
		))
	}
}
