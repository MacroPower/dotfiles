package closer

import (
	"fmt"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
)

// The roles of the agents of a launch. The config of a run can name one
// model per role.
const (
	roleImplementer = "implementer"
	roleSync        = "sync"
	roleReviewer    = "reviewer"
	roleFixer       = "fixer"
	roleNarrow      = "narrow"
)

// The statuses of the result of a launch.
const (
	statusApproved = "approved"

	// statusLandable is the status of a change that lands with open
	// findings, because it is a strict improvement and no finding is a
	// regression.
	statusLandable = "landable"

	// statusObsolete is the status of a task whose problem an earlier
	// commit resolved.
	statusObsolete = "obsolete"

	statusAbandoned = "abandoned"
	statusRejected  = "rejected"

	// statusUnconverged is the status of a change whose findings remain
	// open at the cap.
	statusUnconverged = "unconverged"

	// statusError is the status of a launch in which an agent and its
	// retry returned nothing.
	statusError = "error"
)

const (
	statusImplemented = "implemented"
	statusSynced      = "synced"
	verdictReject     = "reject"
	severityMinor     = "minor"
	actionRebutted    = "rebutted"
)

// maxRepairs is how many times the action of an unconverged result asks
// for a relaunch of the task. The cap ends the work on a task that does not
// converge.
const maxRepairs = 2

// roles lists the roles of the agents.
var roles = []string{roleImplementer, roleSync, roleReviewer, roleFixer, roleNarrow}

// launchInput is the input of [closeTask].
type launchInput struct {
	Run  string `json:"run"`
	Repo string `json:"repo"`
	Base string `json:"base"`

	// Result is the file that keeps the result of the launch, for the file
	// command. The launch package sets it.
	Result string     `json:"result,omitempty"`
	Task   launchTask `json:"task"`

	// Rounds is the count of review rounds before the final cycle.
	Rounds int `json:"rounds"`

	// PR says whether the landings of the run propose pull requests. The
	// landing of such a run records no commit on the base branch.
	PR bool `json:"pr"`
}

// launchTask is the task of a [launchInput].
type launchTask struct {
	// Resume is nil for a launch that starts at the implementer.
	Resume *resume `json:"resume,omitempty"`

	Ref      string `json:"ref"`
	Title    string `json:"title"`
	Worktree string `json:"wt"`

	// Branch is the branch of the task. A landing that proposes a pull
	// request renames the branch.
	Branch string `json:"branch"`

	// Dir is the directory of the task in the run directory.
	Dir string `json:"dir"`

	// PR is the pull request that the task records in the repository of
	// the run. Only the relaunch of a proposed task has one.
	PR string `json:"pr,omitempty"`

	// Repos holds the other repositories that the task changes. It leaves
	// out each repository whose pull request merged.
	Repos []launchRepo `json:"repos,omitempty"`

	// Repairs is how many relaunches of the task followed an unconverged
	// result, with this launch.
	Repairs int `json:"repairs,omitempty"`
}

// launchRepo is one other repository of a [launchTask].
type launchRepo struct {
	Name string `json:"name"`

	// Repo is the main checkout of the repository.
	Repo     string `json:"repo"`
	Base     string `json:"base"`
	Worktree string `json:"wt"`
	Branch   string `json:"branch"`

	// Message is the file that holds the message of the repository.
	Message string `json:"msg"`
	PR      string `json:"pr,omitempty"`
}

// resume holds what a relaunch learns from the earlier launches.
type resume struct {
	// Summary and Notes hold the text that the agents of the earlier
	// launches stored. Each is empty when no agent stored it.
	Summary string `json:"summary"`
	Notes   string `json:"notes"`

	// Sync says why the branch does not land. It is empty for a
	// launch without a sync agent.
	Sync string `json:"sync,omitempty"`

	// Round is the first review round, and LastRound is the cap.
	Round     int `json:"round"`
	LastRound int `json:"lastRound"`
}

// result is the outcome of a launch.
type result struct {
	// Action is what the orchestrator does with the result.
	Action string `json:"action,omitempty"`

	Status  string `json:"status"`
	Ref     string `json:"ref"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Notes   string `json:"notes"`

	// File is the file that holds the result. Only the output of the step
	// command names it.
	File string `json:"file,omitempty"`

	// Defects holds the faults outside the task that the agents found.
	// Followups holds one task per open finding of a landable change.
	Defects   []newTask `json:"defects"`
	Followups []newTask `json:"followups"`
	Findings  []finding `json:"findings"`

	// Rounds is the number of the last round that started.
	Rounds int `json:"rounds"`

	// BoundedReview says whether the last review covered only the final
	// fixes and the merge that came with them.
	BoundedReview bool `json:"boundedReview"`
}

// newTask is one task that the orchestrator files. Its type becomes its
// label.
type newTask struct {
	Title       string `json:"title"`
	Type        string `json:"type"`
	Description string `json:"description"`
}

// finding is one fault that a reviewer reports.
type finding struct {
	Severity   string `json:"severity"`
	Location   string `json:"location"`
	Problem    string `json:"problem"`
	Evidence   string `json:"evidence"`
	Fix        string `json:"fix"`
	Regression bool   `json:"regression"`

	// FixTested says whether the reviewer ran the fix. A review of an
	// earlier version of the program lacks the field, so the schema does not
	// require it.
	FixTested bool `json:"fix_tested"`
}

// implementation is the result of an implementer.
type implementation struct {
	Status  string    `json:"status"`
	Summary string    `json:"summary"`
	Notes   string    `json:"notes"`
	Defects []newTask `json:"defects"`
}

// syncReport is the result of a sync agent.
type syncReport struct {
	Report string `json:"report"`

	implementation
}

// review is the result of a reviewer.
type review struct {
	Verdict      string    `json:"verdict"`
	RejectReason string    `json:"reject_reason"`
	Findings     []finding `json:"findings"`
	ImprovesBase bool      `json:"improves_base"`
}

// repair is the result of a fixer.
type repair struct {
	Summary string `json:"summary"`
	Notes   string `json:"notes"`

	// Merge is the report on the merge of the base branch. It is empty
	// when the fixer did not merge.
	Merge     string     `json:"merge"`
	Responses []response `json:"responses"`
	Defects   []newTask  `json:"defects"`

	// Withdrawn holds the numbers of the defects so far that no longer
	// hold. The numbers count from 1.
	Withdrawn []int `json:"withdrawn_defects"`
	GaveUp    bool  `json:"gave_up"`
}

// response is the answer of a fixer to one finding.
type response struct {
	Action string `json:"action"`
	Detail string `json:"detail"`

	// Finding is the number of the finding, which counts from 1.
	Finding int `json:"finding"`
}

// narrowed is the result of the agent that narrows the claims of a
// landable change.
type narrowed struct {
	Summary   string    `json:"summary"`
	Notes     string    `json:"notes"`
	Followups []newTask `json:"followups"`
	Defects   []newTask `json:"defects"`
}

// settles reports whether every finding is minor and none is a
// regression. A blocker, a major finding, or a regression of any severity
// keeps the task in the loop of full reviews.
func settles(findings []finding) bool {
	return !slices.ContainsFunc(findings, func(f finding) bool {
		return f.Severity != severityMinor || f.Regression
	})
}

// loopState is one replay of [closeTask].
type loopState struct {
	ask launch.Ask

	// relaunch is the command that starts the task again after an error.
	relaunch string

	// synced is the report of the sync agent, and it is nil without one.
	synced *string

	// merge is the report of the last fixer on its merge, for the review
	// that follows it.
	merge string

	// rebutted holds the rebuttals of the launch as items of a list.
	rebutted []string

	// carried is the bounded review before the cap that becomes the review
	// of the next round, in place of a new reviewer.
	carried *review

	out result

	launchInput

	cap int
}

// closeTask is the [launch.Loop] that closes one task. It implements the
// task in its worktree. Then it loops adversarial review and fixes until a
// reviewer has no findings, has only minor findings, or the task reaches
// its cap. The agents run one after another:
//
//   - One implementer, or one sync agent, which merges the base branch into
//     a branch that does not land and repairs the change.
//   - A new adversarial reviewer per round.
//   - A new fixer per round, which answers each finding and merges the base
//     branch.
//   - At the cap or after a round of minor findings, a bounded cycle. A
//     fixer applies only exact fixes, one bounded review follows, and then
//     an agent narrows the claims of the change.
//
// Prompts must not state the round cap or say that a cycle is the last.
// Agents that know the cap rush or soften their work near it.
//
// The implementer writes the summary and the notes of the result. Each
// fixer, the sync agent, and the narrowing agent receive both in the
// prompt and return them revised for the whole change. So a fix that
// overturns a statement also corrects it. A task that resumes starts with
// the summary and the notes that the args command read from the files of
// the task. The program removes both files when it starts a task at the
// implementer, so each one is empty when no agent wrote its file after
// that start. The error, rejected, and unconverged results replace the
// notes with their reason.
//
// The defects of the result start as the list of the implementer. A task
// that resumes at a review round starts with an empty list, or with the
// list of its sync agent. Each fixer receives the list in the prompt, adds
// the defects that it found, and withdraws entries by number. On a
// landable result, the narrowing agent receives the list and adds its
// defects last. No agent copies the list, so no entry changes on the way
// to the orchestrator. Every result carries the list, whatever its status.
//
// An unconverged result asks for a relaunch when its last reviewer left a
// tested fix, up to [maxRepairs] times per task.
func closeTask(input launchInput, ask launch.Ask) (result, error) {
	l := &loopState{ask: ask, launchInput: input, relaunch: program + " args " + input.Task.Ref}
	l.out = result{
		Ref: input.Task.Ref, Title: input.Task.Title,
		Defects: []newTask{}, Findings: []finding{}, Followups: []newTask{},
	}

	first := 1
	l.cap = max(input.Rounds, first)

	if resumed := input.Task.Resume; resumed != nil {
		first, l.cap = resumed.Round, resumed.LastRound
		l.out.Summary, l.out.Notes = resumed.Summary, resumed.Notes

		if first == l.cap {
			// A launch with --final ends with its first round. Its relaunch
			// takes the flag too, because a plain relaunch gives the task
			// each round up to the cap of the run.
			l.relaunch += " --final"
		}
	}

	ended, err := l.begin()

	for number := first; err == nil && !ended; number++ {
		ended, err = l.round(number)
	}

	return l.out, err
}

// done ends the launch with a status. It gives the result the action of
// the orchestrator.
func (l *loopState) done(status string) {
	l.out.Status = status
	l.out.Action = l.action()
}

// failed ends a launch whose agent and its retry returned nothing.
// relaunch is the command that starts the task again.
func (l *loopState) failed(who, relaunch string) {
	l.out.Status = statusError
	l.out.Notes = who + " returned nothing"
	l.out.Action = fmt.Sprintf(
		"Relaunch the task one time: run `%s`, and start the agent that it prints. If that relaunch ends in error as"+
			" well, note the task with `%s`.",
		relaunch, l.noteCommand(),
	)
}

// takes keeps the summary, the notes, and the defects of an agent.
func (l *loopState) takes(summary, notes string, defects []newTask) {
	l.out.Summary, l.out.Notes, l.out.Defects = summary, notes, defects
}

// begin runs the agent before the first review, and it reports whether the
// launch ended.
func (l *loopState) begin() (bool, error) {
	switch resumed := l.Task.Resume; {
	case resumed == nil:
		return l.implement()
	case resumed.Sync != "":
		return l.sync(resumed.Sync)
	default:
		return false, nil
	}
}

// implement runs the implementer.
func (l *loopState) implement() (bool, error) {
	got, err := askAgent[implementation](l, "impl "+l.Task.Ref, roleImplementer, "implement.tmpl", &promptData{})
	if err != nil {
		return false, err
	}

	if got == nil {
		l.failed("the implementer", l.relaunch)

		return true, nil
	}

	l.takes(got.Summary, got.Notes, got.Defects)

	if got.Status != statusImplemented {
		l.done(got.Status)

		return true, nil
	}

	return false, nil
}

// sync runs the agent that merges the base branch and repairs the change.
// reason says why the branch does not land.
func (l *loopState) sync(reason string) (bool, error) {
	got, err := askAgent[syncReport](l, "sync "+l.Task.Ref, roleSync, "sync.tmpl", &promptData{})
	if err != nil {
		return false, err
	}

	if got == nil {
		// The relaunch can wait for days, such as for the end of an outage,
		// so its command holds the reason itself.
		l.failed("the sync agent", l.relaunch+" --sync "+proc.Quote(reason))

		return true, nil
	}

	l.takes(got.Summary, got.Notes, got.Defects)

	if got.Status != statusSynced {
		l.done(statusAbandoned)

		return true, nil
	}

	l.synced = &got.Report

	return false, nil
}

// round runs one round of review and fixes, and it reports whether the
// launch ended.
func (l *loopState) round(number int) (bool, error) {
	l.out.Rounds = number

	got, err := l.review(number)
	if err != nil {
		return false, err
	}

	if got == nil {
		l.failed(fmt.Sprintf("the reviewer of round %d", number), l.relaunch)

		return true, nil
	}

	if got.Verdict == verdictReject {
		l.out.Notes, l.out.Findings = got.RejectReason, got.Findings
		l.done(statusRejected)

		return true, nil
	}

	if len(got.Findings) == 0 {
		l.done(statusApproved)

		return true, nil
	}

	// The bounded cycle starts at the cap, and before the cap after a round
	// whose findings are all minor and none a regression.
	capped := number >= l.cap
	bounded := capped || settles(got.Findings)

	ended, err := l.fix(number, got.Findings, bounded)
	if err != nil || ended || !bounded {
		return ended, err
	}

	return l.bounded(number, got.Findings, capped)
}

// review returns the review of a round. The result is nil when the
// reviewer returned nothing.
func (l *loopState) review(number int) (*review, error) {
	if carried := l.carried; carried != nil {
		l.carried = nil

		return carried, nil
	}

	return askAgent[review](
		l,
		fmt.Sprintf("review %s r%d", l.Task.Ref, number),
		roleReviewer,
		"review.tmpl",
		&promptData{Afresh: number > 1},
	)
}

// fix runs the fixer of a round, and it reports whether the launch ended.
// With exact, the fixer applies only the exact fix of each finding.
func (l *loopState) fix(number int, findings []finding, exact bool) (bool, error) {
	got, err := askAgent[repair](
		l, fmt.Sprintf("fix %s r%d", l.Task.Ref, number), roleFixer, "fix.tmpl",
		&promptData{Number: number, Findings: findings, Exact: exact},
	)
	if err != nil {
		return false, err
	}

	if got == nil {
		l.out.Findings = findings
		l.failed(fmt.Sprintf("the fixer of round %d", number), l.relaunch)

		return true, nil
	}

	l.merge = got.Merge

	defects := []newTask{}

	for n, defect := range l.out.Defects {
		if !slices.Contains(got.Withdrawn, n+1) {
			defects = append(defects, defect)
		}
	}

	l.takes(got.Summary, got.Notes, append(defects, got.Defects...))

	if got.GaveUp {
		l.out.Findings = findings
		l.done(statusAbandoned)

		return true, nil
	}

	for n, f := range findings {
		// The first response to a finding counts.
		at := slices.IndexFunc(got.Responses, func(r response) bool { return r.Finding == n+1 })
		if at >= 0 && got.Responses[at].Action == actionRebutted {
			l.rebutted = append(
				l.rebutted, fmt.Sprintf("- %s: %s\n  Rebuttal: %s", f.Location, f.Problem, got.Responses[at].Detail),
			)
		}
	}

	return false, nil
}

// bounded runs the cycle of one bounded review of the exact fixes and of
// the merge of the base branch that came with them, then lands or notes
// the task. It reports whether the launch ended.
//
// The bounded cycle at the cap is the final cycle, and there the task lands
// when no open finding is a regression. Before the cap, the task lands only
// when every open finding is minor and none is a regression. Every other
// result before the cap becomes the review of the next round.
func (l *loopState) bounded(number int, fixed []finding, capped bool) (bool, error) {
	l.out.Rounds = number + 1
	l.out.BoundedReview = true

	name := "final"
	if !capped {
		name = fmt.Sprintf("r%d bounded", number)
	}

	got, err := askAgent[review](
		l, "review "+l.Task.Ref+" "+name, roleReviewer, "review.tmpl", &promptData{Bounded: true, Findings: fixed},
	)
	if err != nil {
		return false, err
	}

	if got == nil && capped {
		// The fixer applied the fixes of these findings already, so no
		// reviewer left a fix for a relaunch.
		l.unconverged("the final reviewer returned nothing, so the findings of the last round stand unverified", fixed)

		return true, nil
	}

	accepted := got != nil && got.Verdict != verdictReject

	if accepted && len(got.Findings) == 0 {
		l.done(statusApproved)

		return true, nil
	}

	if accepted && got.ImprovesBase && lands(got.Findings, capped) {
		return true, l.narrow(got.Findings)
	}

	if capped {
		l.unconverged(got.RejectReason, got.Findings)

		if !accepted {
			// The reviewer says that no fix repairs the approach.
			return true, nil
		}

		return true, l.offerRepair()
	}

	// A bounded review that returned nothing leaves carried empty, so the
	// next round runs a full review.
	l.out.BoundedReview = false
	l.carried = got

	return false, nil
}

// lands reports whether a change lands with its open findings.
func lands(findings []finding, capped bool) bool {
	if !capped {
		return settles(findings)
	}

	return !slices.ContainsFunc(findings, func(f finding) bool { return f.Regression })
}

// unconverged ends the launch with open findings. Its action notes the
// task.
func (l *loopState) unconverged(notes string, findings []finding) {
	l.out.Notes, l.out.Findings = notes, findings
	l.done(statusUnconverged)
}

// offerRepair makes the action of an unconverged result relaunch the task
// when the last reviewer tested the fix of an open finding. After
// [maxRepairs] such relaunches, the action still notes the task.
//
// The program writes the reason of the relaunch, so the reason holds every
// open finding and does not name a cap.
func (l *loopState) offerRepair() error {
	tested := slices.ContainsFunc(l.out.Findings, func(f finding) bool { return f.FixTested })
	if !tested || l.Task.Repairs >= maxRepairs {
		return nil
	}

	reason, err := launch.Render(loadPrompts, "repair.tmpl", &promptData{loopState: l, Findings: l.out.Findings})
	if err != nil {
		return err //nolint:wrapcheck // the error names the template
	}

	reason = proc.Quote(strings.TrimSpace(reason))

	// The command leaves out --final, so the relaunch can review its fixes in
	// a full round.
	l.out.Action = fmt.Sprintf(
		"Relaunch the task, because its last reviewer tested a fix: run `%s args %s --sync %s`, and start the agent that"+
			" it prints.",
		program,
		l.Task.Ref,
		reason,
	)

	return nil
}

// narrow runs the agent that narrows the claims of a landable change.
func (l *loopState) narrow(findings []finding) error {
	got, err := askAgent[narrowed](l, "narrow "+l.Task.Ref, roleNarrow, "narrow.tmpl", &promptData{Findings: findings})
	if err != nil {
		return err
	}

	if got == nil {
		l.unconverged("the change is a strict improvement, but the narrowing agent returned nothing", findings)

		return l.offerRepair()
	}

	l.takes(got.Summary, got.Notes, append(l.out.Defects, got.Defects...))

	l.out.Findings, l.out.Followups = findings, got.Followups
	l.done(statusLandable)

	return nil
}

// askAgent asks for an agent and its retry. The template gives the
// assignment and the schema of the result, which is nil when both returned
// nothing.
func askAgent[T any](l *loopState, label, role, template string, data *promptData) (*T, error) {
	data.loopState = l

	prompt, err := launch.Render(loadPrompts, template, data)
	if err != nil {
		return nil, err //nolint:wrapcheck // the error names the template
	}

	schema, err := launch.Render(loadSchemas, template, data)
	if err != nil {
		return nil, err //nolint:wrapcheck // the error names the template
	}

	//nolint:wrapcheck // the error names the agent
	return launch.AttemptAs[T](l.ask, launch.Call{Label: label, Role: role, Prompt: prompt, Schema: schema})
}

// action returns what the orchestrator does with the result. Each result
// carries its action, with the command that the orchestrator runs. So the
// orchestrator does not map a status to its commands from the text of the
// skill. A long run can drop that text from its context.
func (l *loopState) action() string {
	var action string

	switch l.out.Status {
	case statusApproved:
		action = sentence(l.landAction())
	case statusLandable:
		action = l.landableAction()
	case statusObsolete:
		return l.closeAction()
	default:
		return l.noteAction()
	}

	if l.out.BoundedReview {
		// The orchestrator reports each task that landed after such a
		// review.
		action += " The last review covered only the final fixes and any merge of the base branch that came with them," +
			" so record the task in notes.md."
	}

	return action
}

// sentence returns a text with a capital letter.
func sentence(text string) string {
	return strings.ToUpper(text[:1]) + text[1:]
}

func (l *loopState) landAction() string {
	return fmt.Sprintf("land the task: run `%s land %s --next` in a background Bash call.", program, l.Task.Ref)
}

func (l *loopState) noteCommand() string {
	return fmt.Sprintf("%s set %s noted --note '<the reason and the open findings>'", program, l.Task.Ref)
}

// prs returns the pull requests that the task records, in the repository
// of the run first.
func (l *loopState) prs() []string {
	found := []string{l.Task.PR}
	for _, other := range l.Task.Repos {
		found = append(found, other.PR)
	}

	return slices.DeleteFunc(found, func(pr string) bool { return pr == "" })
}

// pullRequests returns how an action names pull requests, their pronoun,
// and the pronoun with its verb.
func pullRequests(prs []string) (string, string, string) {
	if len(prs) > 1 {
		return "pull requests " + strings.Join(prs, " and "), "them", "each is"
	}

	return "pull request " + prs[0], "it", "it is"
}

func (l *loopState) noteAction() string {
	text := fmt.Sprintf(
		"Note the task: run `%s`. The command adds the note to the aven task, with each branch of the task and the work"+
			" clone that holds it, sets the aven task to todo, and keeps the branch. Describe the findings in the note,"+
			" and do not count the review rounds or the relaunches there. Do not force the task through.",
		l.noteCommand(),
	)

	// The program contacts no remote, so the orchestrator closes a pull
	// request or leaves it open.
	if prs := l.prs(); len(prs) > 0 {
		named, it, _ := pullRequests(prs)
		text += fmt.Sprintf(" Leave the %s open for the user, and record %s in notes.md.", named, it)
	}

	return text
}

func (l *loopState) closeAction() string {
	text := fmt.Sprintf(
		"close the task: run `%s set %s closed --note '<the evidence>'` with the evidence that the notes give. The"+
			" command adds the note to the aven task and sets the aven task to done.",
		program, l.Task.Ref,
	)

	prs := l.prs()
	if len(prs) == 0 {
		return sentence(text)
	}

	named, it, state := pullRequests(prs)

	return fmt.Sprintf(
		"Close the %s with mcp__github__update_pull_request when %s open, and record %s in notes.md. Then %s",
		named, state, it, text,
	)
}

// landableAction returns the action of a landable result. The command
// names the ID of each follow-up, and it reads the entries from the file
// of the result.
func (l *loopState) landableAction() string {
	if len(l.out.Followups) == 0 {
		return sentence(l.landAction())
	}

	words := []string{program, "file", l.Task.Ref, proc.Quote(l.Result)}
	for n := range l.out.Followups {
		words = append(words, fmt.Sprintf("F%d", n+1))
	}

	return fmt.Sprintf(
		"File each entry of followups as an aven task: run `%s`. When the command fails, repair the cause that its error"+
			" names, and run it again. Then %s",
		strings.Join(words, " "),
		l.landAction(),
	)
}
