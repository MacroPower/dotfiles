package review

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

// roleDefault is the role whose model the agents of every other role run
// on, when their role has no model of its own.
const roleDefault = "default"

// roles lists the roles that take a model of their own.
var roles = []string{roleReviewer, roleReviser}

// models returns the model of each role that has one. The agents of a role
// that models leaves out follow the session model.
func (c *config) models() map[string]string {
	found := map[string]string{}

	for _, role := range roles {
		model := c.Models[role]
		if model == "" {
			model = c.Models[roleDefault]
		}

		if model != "" {
			found[role] = model
		}
	}

	return found
}

// reviewLaunch is the launch of a task.
type reviewLaunch = launch.Launch[launchInput, result]

// heldLaunch returns the launch of an inflight task, which must be able to
// continue.
func (r *run) heldLaunch(ref string) (*reviewLaunch, error) {
	held, err := launch.Open(r.taskDir(ref), r.loop)
	if err != nil {
		return nil, fmt.Errorf(
			"the launch of %s cannot continue: %w. Start a new launch with `%s relaunch %s`", ref, err, program, ref,
		)
	}

	return held, nil
}

// printAgent prints the AGENT line of the agent that a launch waits for.
func (r *run) printAgent(held *reviewLaunch) error {
	agent, err := held.Agent(r.st.Config.models())
	if err != nil {
		return fmt.Errorf("writing the assignment of the agent: %w", err)
	}

	line, err := runs.Encode(agent, "")
	if err != nil {
		return fmt.Errorf("encoding the agent: %w", err)
	}

	r.printf("AGENT %s", line)

	return nil
}

// launchRounds returns the count of review rounds of the next launch of a
// task.
//
// The cap of each launch counts from the first round of that launch. A
// launch that only applies answers to a task that an earlier launch of the
// run reviewed gets one round. Such answers are the answers of the user to
// questions and the fixes that the reviews of other tasks hand to the
// task. Each answer that changes what the task covers carries the full
// flag. A split, a routed issue, and a close that the user turned down
// give such answers. Each launch with such an answer gets the full count
// of the run. So do the first launch of a task, the launch after the add
// command of a settled task, and the launch after an error that left a
// change to the task without a review. A light launch reviews the task only
// when its reviser asks for a reviewer, and the count then applies to that
// review.
func (c *config) launchRounds(t *task) int {
	full := t.Full || slices.ContainsFunc(t.Answers, func(a *answer) bool { return a.Full })
	if t.Round > 1 && len(t.Answers) > 0 && !full {
		return 1
	}

	return c.Rounds
}

// launchInput returns the input of the next launch of a task.
//
// The input does not hold the models of the run. [run.printAgent] reads
// them for each agent, so a config change applies to the next agent of a
// launch that runs.
func (r *run) launchInput(ref string) launchInput {
	t := r.st.Tasks[ref]
	input := launchInput{
		Run:    r.dir,
		Repo:   r.repo,
		Base:   r.st.Config.Base,
		Rounds: r.st.Config.launchRounds(t),
		Task:   launchTask{Ref: ref, Title: t.Title, Dir: r.taskDir(ref), Worktree: r.worktree(ref)},
	}

	if t.Round <= 1 && len(t.Answers)+len(t.Asked)+len(t.Reported) == 0 {
		return input
	}

	next := &resume{
		Round:        t.Round,
		Answers:      []userAnswer{},
		Orchestrated: []orchestratorAnswer{},
		Fixes:        []routedFix{},
		Asked:        t.Asked,
		Reported:     t.Reported,
		Light:        t.light(),
	}

	for _, a := range t.Answers {
		switch {
		case a.From != "":
			next.Fixes = append(next.Fixes, routedFix{From: a.From, Problem: a.Problem, Fix: a.Fix})
		case a.Reason != "":
			next.Orchestrated = append(
				next.Orchestrated, orchestratorAnswer{Question: a.Question, Answer: a.Answer, Reason: a.Reason},
			)

		default:
			next.Answers = append(next.Answers, userAnswer{Question: a.Question, Answer: a.Answer})
		}
	}

	input.Task.Resume = next

	return input
}

// start starts one launch of a task, and it prints the AGENT line of its
// first agent.
//
// The launch does not write an aven field. The first launch of a task in
// the run reads the count of the task, and a later launch keeps that
// count. The step command sets the marker to the count plus 1, so the run
// adds at most one review to the task.
func (r *run) start(ref string) error {
	t := r.st.Tasks[ref]

	full, err := r.show(ref)
	if err != nil {
		return err
	}

	if !full.open() {
		return fmt.Errorf("%s is not an open task of aven", ref)
	}

	if project := r.movedTo(full); project != "" {
		return fmt.Errorf(
			"%s moved to the project %s, and this run reviews the project %s. End its review in this run with"+
				" set %s noted --note '<reason>'", ref, project, r.st.Config.Project, ref,
		)
	}

	err = r.keepOriginal(ref, full)
	if err != nil {
		return err
	}

	t.Title = full.Task.Title
	t.Priority = full.Task.Priority

	if t.Launches == 0 {
		// The marker of a later launch can hold the review that this run
		// added, or be missing after a result without an approval.
		t.Count = full.count()
	}

	t.Marked = full.marked()

	err = r.addWorktree(ref)
	if err != nil {
		return err
	}

	err = launch.Begin(r.taskDir(ref), r.launchInput(ref))
	if err != nil {
		return fmt.Errorf("starting the launch of %s: %w", ref, err)
	}

	t.Stopped = false

	for _, a := range t.Answers {
		a.Sent = true
	}

	t.Applied = []string{}
	t.Launches++
	t.State = stateInflight
	t.StartedAt = now()

	held, err := r.heldLaunch(ref)
	if err != nil {
		return err
	}

	return r.printAgent(held)
}

// keepOriginal keeps the task as it was before the first launch of the
// run, because the agents rewrite the description.
func (r *run) keepOriginal(ref string, full *avenTask) error {
	dir := r.taskDir(ref)

	err := os.MkdirAll(filepath.Join(dir, "scratch"), 0o755)
	if err != nil {
		return fmt.Errorf("creating the directory of the task: %w", err)
	}

	before := filepath.Join(dir, "before.md")
	if exists(before) {
		return nil
	}

	context, err := r.aven("context", ref, "--full")
	if err != nil {
		return err
	}

	err = writeFile(filepath.Join(dir, "before-description.md"), full.Description)
	if err != nil {
		return err
	}

	// before.md marks a complete copy, so it comes last.
	return writeFile(before, context+"\n")
}

// writeFile writes a file of the run.
func writeFile(file, text string) error {
	err := runs.WriteFile(file, text)
	if err != nil {
		return fmt.Errorf("writing %s: %w", file, err)
	}

	return nil
}
