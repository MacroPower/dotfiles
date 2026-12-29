package review

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

// maxHeading is the lowest level of a markdown heading.
const maxHeading = 6

var (
	fenceLine   = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})(.*)")
	headingLine = regexp.MustCompile(`^(#{1,6})(\s|$)`)
)

// setupAdd adds the flags of the add command.
func setupAdd(fs *flag.FlagSet) func(*run, []string) error {
	var issues cli.List

	fs.Var(&issues, "issue", "the accepted issue ask `ID` that the task of the one REF covers. Repeat the flag to name"+
		" several asks")

	return func(r *run, args []string) error {
		return r.change(true, func() error { return r.add(args, issues) })
	}
}

// add holds the named tasks. With issues, the one named task covers those
// accepted asks.
func (r *run) add(refs, issues []string) error {
	st := r.st

	if len(issues) > 0 && len(refs) != 1 {
		return fmt.Errorf("%w: --issue takes the one task that covers the accepted issue asks", cli.ErrUsage)
	}

	covered := make([]*ask, 0, len(issues))

	for _, id := range issues {
		a, err := st.ask(id, askAccepted)
		if err != nil {
			return err
		}

		if a.Kind != askIssue {
			return notAnIssue(a)
		}

		if !slices.Contains(covered, a) {
			covered = append(covered, a)
		}
	}

	found, err := r.reviewable(refs)
	if err != nil {
		return err
	}

	var splits map[string]*answer

	if len(covered) > 0 {
		splits, err = r.cover(covered, found[0].Ref)
		if err != nil {
			return err
		}
	}

	for _, row := range found {
		t := st.Tasks[row.Ref]

		switch {
		case t == nil:
			st.Tasks[row.Ref] = newTask(row.Title, row.Priority)
			r.printf("added %s", row.Ref)

		case t.settled():
			t.State = statePending
			t.Errors = 0
			t.Full = true

			r.printf("added %s again, for another review", row.Ref)

		default:
			r.printf("kept %s, which is %s", row.Ref, t.State)
		}
	}

	if len(covered) > 0 {
		r.settleIssues(covered, found[0].Ref, splits, true)
	}

	return r.printAction(r.batchAction)
}

// notAnIssue reports an ask of another kind.
func notAnIssue(a *ask) error {
	return fmt.Errorf("the ask %s is not an issue ask", a.ID)
}

// reviewable returns the task of each ref, which must be a task that the
// run can review.
func (r *run) reviewable(refs []string) ([]avenRow, error) {
	project := r.st.Config.Project
	found := make([]avenRow, 0, len(refs))

	for _, ref := range refs {
		full, err := r.show(ref)
		if err != nil {
			return nil, err
		}

		row := full.Task

		switch {
		case !full.known():
			return nil, unknownTask(ref)
		case row.Project != project:
			return nil, fmt.Errorf(
				"%s belongs to the project %s, and this run reviews the project %s", row.Ref, row.Project, project,
			)

		case row.IsEpic:
			return nil, fmt.Errorf(
				"%s is an epic. The review of each child covers it. `aven epic list %s` prints the children",
				row.Ref, row.Ref,
			)

		case !full.open():
			return nil, fmt.Errorf("%s is %s, so the run does not review it", row.Ref, row.Status)
		}

		if !slices.ContainsFunc(found, func(other avenRow) bool { return other.Ref == row.Ref }) {
			found = append(found, row)
		}
	}

	return found, nil
}

// cover prepares the asks that an existing task covers. Its writes can
// fail, so the caller runs it before it changes the state.
func (r *run) cover(issues []*ask, ref string) (map[string]*answer, error) {
	err := r.checkUnfinished(issues, ref)
	if err != nil {
		return nil, err
	}

	return r.splitAnswers(issues, ref)
}

// splitAnswers returns the answers that tell each task to drop the content
// of a filed split issue, by the ID of the ask.
//
// A task still holds the content of the new task, and the reviser of its
// next launch removes that content. A settled task that moved to another
// project does not get a launch in this run. So splitAnswers writes the
// answer into such a task as a note, and it marks the answer as noted.
//
// A caller runs splitAnswers before its first change of the state, because
// a write that fails must leave each ask accepted for a second call. Each
// ask records its note, so the second call writes only the notes that the
// first call did not write.
func (r *run) splitAnswers(issues []*ask, ref string) (map[string]*answer, error) {
	answers := map[string]*answer{}

	for _, a := range issues {
		if !a.Data.Split {
			continue
		}

		split := &answer{
			Question: "The review found a second change in this task: \"" + a.Data.Title + "\".",
			Answer: fmt.Sprintf("The user moved that change to the new task %s. Remove its content from this task, and"+
				" link the two tasks.", ref),
			Full: true,
		}
		answers[a.ID] = split

		if !r.st.Tasks[a.Ref].settled() {
			continue
		}

		full, err := r.show(a.Ref)
		if err != nil {
			return nil, err
		}

		if r.movedTo(full) == "" {
			continue
		}

		err = r.noteOnce(a, a.Ref, split.Question+"\n\n"+split.Answer)
		if err != nil {
			return nil, err
		}

		split.Noted = true
	}

	return answers, nil
}

// unfinished returns the task that a stopped file command left for an ask,
// and it reports whether a file command can still finish that task.
func (r *run) unfinished(a *ask) (*avenTask, bool, error) {
	if a.Filed == nil {
		return &avenTask{}, false, nil
	}

	full, err := r.show(a.Filed.Ref)

	return full, err == nil && full.exists(), err
}

// report returns the error about a task that a stopped file command left.
func (f *filedTask) report() error {
	merge := ""
	if len(f.IDs) > 1 {
		merge = " --merge"
	}

	return fmt.Errorf(
		"an earlier call created %s for %s and did not finish it. Finish it first with file %s%s, or delete it with"+
			" `aven delete %s`", f.Ref, strings.Join(f.IDs, ", "), strings.Join(f.IDs, " "), merge, f.Ref,
	)
}

// covers reports whether asks holds each ask of the task.
func (f *filedTask) covers(asks []*ask) bool {
	named := ids(asks)

	return !slices.ContainsFunc(f.IDs, func(id string) bool { return !slices.Contains(named, id) })
}

// checkUnfinished returns an error when the command settles an ask whose
// new task is unfinished.
//
// The ask holds the only record of a task that a stopped file command left
// without its epic or its links. checkUnfinished accepts an ask whose task
// is deleted. It also accepts an ask whose task has the given ref when the
// call names every ask of that task. An ask that the call leaves out would
// keep a record that no file command can finish.
func (r *run) checkUnfinished(asks []*ask, ref string) error {
	for _, a := range asks {
		full, left, err := r.unfinished(a)
		if err != nil {
			return err
		}

		if left && (full.Task.Ref != ref || !a.Filed.covers(asks)) {
			return a.Filed.report()
		}
	}

	return nil
}

// releaseDeleted drops the record of each unfinished task that aven shows
// as deleted.
//
// The caller deletes the task of a stopped file command to undo it, such
// as after a wrong --merge. releaseDeleted drops the record from every ask
// of that task, so each of them can get another task. It keeps the record
// when aven does not show the task, because a failed read must not lead to
// a second task for one issue.
func (r *run) releaseDeleted(asks []*ask) error {
	for _, a := range asks {
		if a.Filed == nil {
			continue
		}

		full, err := r.show(a.Filed.Ref)
		if err != nil {
			return err
		}

		if !full.known() || full.exists() {
			continue
		}

		deleted := a.Filed.Ref

		for _, other := range r.st.Asks {
			if other.Filed != nil && other.Filed.Ref == deleted {
				other.Filed = nil
			}
		}
	}

	return nil
}

// settleIssues records the task that covers accepted issue asks. splits
// holds the result of [run.splitAnswers] for the asks. routed says whether
// the user sent the issues to an existing task. That task does not carry
// their descriptions, so its next reviser gets each of them as an answer.
func (r *run) settleIssues(issues []*ask, ref string, splits map[string]*answer, routed bool) {
	for _, a := range issues {
		a.settle("created " + ref)

		a.Created = ref
		a.Filed = nil

		origin := r.st.Tasks[a.Ref]

		if split := splits[a.ID]; split != nil {
			origin.Answers = append(origin.Answers, split)

			if split.Noted {
				r.printf("SPLIT %s got the split of %s as a note", a.Ref, ref)
			} else if origin.settled() {
				origin.State = statePending
			}
		}

		if routed {
			t := r.st.Tasks[ref]
			t.Answers = append(t.Answers, &answer{
				Question: "The review of " + a.Ref + " found the issue \"" + a.Data.Title + "\":\n\n" +
					a.Data.Description,
				Answer: "The user sent this issue to this task. Make sure the task covers it, and drop each point that" +
					" the task already settles.",
				Full: true,
			})
		}
	}
}

// nested returns a markdown text with each heading moved down by the given
// levels. A line that starts with # inside a fenced code block is not a
// heading.
func nested(text string, levels int) string {
	lines := strings.Split(text, "\n")
	fence := ""

	for n, line := range lines {
		mark := fenceLine.FindStringSubmatch(line)
		head := headingLine.FindStringSubmatch(line)

		switch {
		case fence != "":
			if len(mark) > 0 && strings.HasPrefix(mark[1], fence) && strings.TrimSpace(mark[2]) == "" {
				fence = ""
			}

		case mark != nil:
			fence = mark[1]
		case head != nil:
			lines[n] = strings.Repeat("#", min(maxHeading, len(head[1])+levels)) + line[len(head[1]):]
		}
	}

	return strings.Join(lines, "\n")
}

// issueText returns the description of the task that covers the given
// asks.
//
// The first ask gives the description. The reports of the other asks
// follow it under a heading of their own, because each of them can hold a
// fact that the first one lacks.
func issueText(asks []*ask) (string, error) {
	var parts []string

	for n, a := range asks {
		data, err := os.ReadFile(a.Data.File) //nolint:gosec // the program wrote the path
		if err != nil {
			return "", fmt.Errorf("the description of the ask %s is not readable: %w", a.ID, err)
		}

		text := strings.TrimSpace(string(data))

		if n == 0 {
			parts = append(parts, text)

			continue
		}

		if n == 1 {
			parts = append(
				parts,
				"## Additional reports\n\nOther reports name the same issue. They can hold facts that"+
					" the earlier sections do not hold.",
			)
		}

		parts = append(parts, fmt.Sprintf(
			"### Report from the review of %s\n\nTitle: %s\n\n%s", a.Ref, a.Data.Title, nested(text, 2),
		))
	}

	return strings.Join(parts, "\n\n") + "\n", nil
}

// miscEpic returns the ref of the open epic that holds the standalone
// tasks of the project of the run.
func (r *run) miscEpic() (string, error) {
	project := r.st.Config.Project

	rows, err := r.list(project, "--epics")
	if err != nil {
		return "", err
	}

	fix := fmt.Sprintf("File it with `aven add --project %s %s --epic`", project, miscEpic)

	for _, row := range slices.Backward(rows) {
		if row.Title == miscEpic && !row.Deleted {
			fix = fmt.Sprintf("Reopen it with `aven edit %s --status inbox`", row.Ref)
		}
	}

	for _, row := range rows {
		if row.Title == miscEpic && !row.Deleted && slices.Contains(openStatuses, row.Status) {
			return row.Ref, nil
		}
	}

	return "", fmt.Errorf("the project %s has no open %s epic. %s, or pass --epic <ref>", project, miscEpic, fix)
}

// splitEpic returns the open epic of the task that held a second change,
// or an empty text.
//
// The task itself can be an epic by now, such as when a reviser made it
// the epic of its changes. An issue outside the task gives an empty text,
// because the epic of the task says nothing about it. So does an epic of
// another project, because aven refuses to link a task to it. The task or
// its epic can move to another project after the review.
func (r *run) splitEpic(a *ask) (string, error) {
	if !a.Data.Split {
		return "", nil
	}

	epic, err := r.show(a.Ref)
	if err != nil || !epic.known() {
		return "", err
	}

	if !epic.Task.IsEpic {
		if epic.Task.EpicParent == nil {
			return "", nil
		}

		epic, err = r.show(epic.Task.EpicParent.Ref)
		if err != nil {
			return "", err
		}
	}

	if !epic.open() || epic.Task.Project != r.st.Config.Project {
		return "", nil
	}

	return epic.Task.Ref, nil
}

// openEpic returns the ref of an open epic of the project, as aven prints
// it. It returns an error for every other ref. aven checks the epic only
// when it links a task, and the new task exists by then.
func (r *run) openEpic(ref string) (string, error) {
	full, err := r.show(ref)
	if err != nil {
		return "", err
	}

	if !full.open() || !full.Task.IsEpic {
		return "", fmt.Errorf("%s is not an open epic. Pass the ref of an open epic with --epic", ref)
	}

	if project := r.st.Config.Project; full.Task.Project != project {
		return "", fmt.Errorf(
			"the epic %s belongs to the project %s, and this run files tasks in the project %s. Pass an epic of that"+
				" project with --epic", full.Task.Ref, full.Task.Project, project,
		)
	}

	return full.Task.Ref, nil
}

// filing holds the asks of one task that the file command files.
type filing struct {
	kind string
	epic string

	// text is the description of a task that does not exist yet.
	text string

	asks []*ask
}

// setupFile adds the flags of the file command.
func setupFile(fs *flag.FlagSet) func(*run, []string) error {
	merge := fs.Bool(
		"merge",
		false,
		"file one task for all the asks, because they report one issue. The first ask gives"+
			" the title and the start of the description. The default is one task per ask",
	)
	epic := fs.String(
		"epic",
		"",
		"the open epic `REF` of each new task. The default for a second change of a task is the"+
			" epic of that task, and the default for every other issue is the "+miscEpic+" epic of the project",
	)
	kind := cli.Choice(fs, "type", issueTypes, "the label `TYPE` of each issue whose agent did not give a type")

	return func(r *run, args []string) error {
		return r.change(true, func() error { return r.file(args, *merge, *epic, kind.Value) })
	}
}

// file files accepted issue asks as tasks, one per ask or one for all of
// them.
//
// The command checks every ask, type, epic, and description before its
// first write, so a refused command files nothing. It does not look for
// duplicates. Two reports of one issue can use different words, so the
// caller compares the issues with the open tasks.
func (r *run) file(named []string, merge bool, epic, kind string) error {
	filings, err := r.plan(named, merge, epic, kind)
	if err != nil {
		return err
	}

	// An --epic of this call replaces the recorded epic. Record it before
	// the first write, because this call can stop as well, and the command
	// that finishes the task does not name the epic.
	for _, f := range filings {
		for _, a := range f.asks {
			if a.Filed != nil {
				a.Filed.Epic = f.epic
			}
		}
	}

	err = r.st.save(r.dir)
	if err != nil {
		return err
	}

	labels, err := r.labels()
	if err != nil {
		return err
	}

	for _, f := range filings {
		if slices.Contains(labels, f.kind) {
			continue
		}

		_, err = r.aven("label", "create", f.kind)
		if err != nil {
			return err
		}

		labels = append(labels, f.kind)
	}

	for _, f := range filings {
		err = r.fileOne(f)
		if err != nil {
			return err
		}
	}

	return r.printAction(r.batchAction)
}

// plan returns the tasks that the file command files or finishes.
func (r *run) plan(named []string, merge bool, epic, kind string) ([]*filing, error) {
	chosenEpic := ""

	if epic != "" {
		var err error

		chosenEpic, err = r.openEpic(epic)
		if err != nil {
			return nil, err
		}
	}

	groups, err := r.groups(named, merge)
	if err != nil {
		return nil, err
	}

	var (
		filings []*filing
		untyped []string
		misc    string
	)

	for _, asks := range groups {
		f := &filing{asks: asks, epic: chosenEpic, kind: kind}
		filings = append(filings, f)

		if half := asks[0].Filed; half != nil {
			// The task exists with its label and its description. The flags
			// of this call can differ from those of the call that stopped,
			// so the record gives the type and the epic.
			f.kind = half.Type

			if f.epic == "" {
				f.epic, err = r.openEpic(half.Epic)
				if err != nil {
					return nil, err
				}
			}

			continue
		}

		for _, a := range slices.Backward(asks) {
			if a.Data.Type != "" {
				f.kind = a.Data.Type
			}
		}

		if f.kind == "" {
			untyped = append(untyped, ids(asks)...)
		}

		for _, a := range asks {
			if f.epic != "" {
				break
			}

			f.epic, err = r.splitEpic(a)
			if err != nil {
				return nil, err
			}
		}

		if f.epic == "" && misc == "" {
			misc, err = r.miscEpic()
			if err != nil {
				return nil, err
			}
		}

		if f.epic == "" {
			f.epic = misc
		}

		f.text, err = issueText(asks)
		if err != nil {
			return nil, err
		}
	}

	if len(untyped) > 0 {
		return nil, fmt.Errorf(
			"the agents did not give a type for %s. Pass --type with the Conventional Commits type of the change. File"+
				" issues of different types with one command per type", strings.Join(untyped, ", "),
		)
	}

	return filings, nil
}

// groups returns the accepted issue asks of each task that the file
// command files.
//
// With merge, one task covers every ask. groups leaves out an ask whose
// task an earlier call finished, so a caller can run a command again after
// an error. It returns an error when an ask is not ready, or when the
// groups differ from those of a call that stopped in the middle of a task.
func (r *run) groups(named []string, merge bool) ([][]*ask, error) {
	picked, err := r.pickIssues(named)
	if err != nil {
		return nil, err
	}

	wanted := [][]*ask{picked}
	if !merge {
		wanted = slices.Collect(slices.Chunk(picked, 1))
	}

	var groups [][]*ask

	for _, group := range wanted {
		var finished, rest []*ask

		for _, a := range group {
			if a.State == askSettled {
				finished = append(finished, a)
			} else {
				rest = append(rest, a)
			}
		}

		if len(finished) > 0 && len(rest) > 0 {
			ref := finished[0].Created

			return nil, fmt.Errorf(
				"the ask %s already has the task %s. To send the other asks to that task, run add %s --issue %s",
				finished[0].ID, ref, ref, strings.Join(ids(rest), " --issue "),
			)
		}

		for _, a := range finished {
			r.printf("kept %s, which has the task %s", a.ID, a.Created)
		}

		err = r.releaseDeleted(rest)
		if err != nil {
			return nil, err
		}

		for _, a := range rest {
			if a.Filed != nil && (len(a.Filed.IDs) != len(rest) || !a.Filed.covers(rest)) {
				return nil, a.Filed.report()
			}
		}

		if len(rest) > 0 {
			groups = append(groups, rest)
		}
	}

	return groups, nil
}

// pickIssues returns the ask of each ID, which must be an issue that the
// user accepted or that has a task.
func (r *run) pickIssues(named []string) ([]*ask, error) {
	picked := make([]*ask, 0, len(named))

	for _, id := range named {
		a, err := r.st.ask(id, askOpen, askAccepted, askSettled)
		if err != nil {
			return nil, err
		}

		switch {
		case a.Kind != askIssue:
			return nil, notAnIssue(a)
		case a.State == askOpen:
			return nil, fmt.Errorf(
				"the user has not accepted the ask %s. Record the answer of the user with answer %s '%s' first",
				a.ID, a.ID, labelCreate,
			)

		case a.State == askSettled && a.Created == "":
			return nil, fmt.Errorf("the ask %s is settled without a task: %s", a.ID, a.Outcome)
		case slices.Contains(picked, a):
			return nil, fmt.Errorf("the command names the ask %s twice", a.ID)
		}

		picked = append(picked, a)
	}

	return picked, nil
}

// create creates the task of a filing. It saves the ref, the type, and the
// epic of the task before the next aven write. So a second call after an
// error finishes that task and does not create another one.
func (r *run) create(f *filing) error {
	args := []string{
		"add", "--project", r.st.Config.Project, "--label", f.kind, "--description-stdin", "--", f.asks[0].Data.Title,
	}

	out, err := proc.Run(r.repo, f.text, "aven", args...)
	if err != nil {
		return err //nolint:wrapcheck // the error names the command
	}

	made := createdRef.FindStringSubmatch(out.Stdout)
	if made == nil {
		return fmt.Errorf(
			"aven add printed no ref of the task for %s:\n%s", strings.Join(ids(f.asks), ", "), out.Stdout,
		)
	}

	for _, a := range f.asks {
		a.Filed = &filedTask{Ref: made[1], IDs: ids(f.asks), Type: f.kind, Epic: f.epic}
	}

	return r.st.save(r.dir)
}

// fileOne creates the task of accepted issue asks, links it, and adds it
// to the run. When a write fails, the next call continues with that task.
// aven accepts a link that exists already, so the call can repeat one.
func (r *run) fileOne(f *filing) error {
	named := ids(f.asks)

	if f.asks[0].Filed == nil {
		err := r.create(f)
		if err != nil {
			return err
		}
	}

	ref := f.asks[0].Filed.Ref

	full, err := r.show(ref)
	if err != nil {
		return err
	}

	if !full.known() {
		return fmt.Errorf(
			"aven does not show the new task %s of %s. Run the command again, or drop the issue with defer %s",
			ref, strings.Join(named, ", "), strings.Join(named, " "),
		)
	}

	reporters, err := r.linkIssue(f, full)
	if err != nil {
		return err
	}

	splits, err := r.splitAnswers(f.asks, ref)
	if err != nil {
		return err
	}

	title := full.Task.Title

	err = runs.AppendFile(filepath.Join(r.dir, "notes.md"), fmt.Sprintf(
		"- Filed %s (%s, epic %s) for %s from the review of %s: %s\n",
		ref, f.kind, f.epic, strings.Join(named, ", "), strings.Join(reporters, ", "), title,
	))
	if err != nil {
		return err //nolint:wrapcheck // the error names the file
	}

	// The queue can have added the task after an earlier call stopped.
	if r.st.Tasks[ref] == nil {
		r.st.Tasks[ref] = newTask(title, full.Task.Priority)
	}

	r.settleIssues(f.asks, ref, splits, false)

	err = r.st.save(r.dir)
	if err != nil {
		return err
	}

	r.printf("FILED %s for %s type=%s epic=%s %s", ref, strings.Join(named, " "), f.kind, f.epic, quoted(title))

	return nil
}

// linkIssue links the new task of a filing to its epic and to each task
// that reported one of its issues. It returns the refs of those tasks.
func (r *run) linkIssue(f *filing, full *avenTask) ([]string, error) {
	ref := f.asks[0].Filed.Ref

	if parent := full.Task.EpicParent; parent != nil {
		// An earlier call or a reviser of the task put it in this epic.
		f.epic = parent.Ref
	} else {
		_, err := r.aven("epic", "add", ref, f.epic)
		if err != nil {
			return nil, err
		}
	}

	var reporters []string

	for _, a := range f.asks {
		if slices.Contains(reporters, a.Ref) {
			continue
		}

		reporters = append(reporters, a.Ref)

		origin, err := r.show(a.Ref)
		if err != nil {
			return nil, err
		}

		if !origin.exists() {
			r.warnf("%s does not exist any more, so %s has no link to it", a.Ref, ref)

			continue
		}

		if origin.Task.Ref == f.epic {
			continue
		}

		_, err = r.aven("related", "add", ref, a.Ref)
		if err != nil {
			return nil, err
		}
	}

	return reporters, nil
}
