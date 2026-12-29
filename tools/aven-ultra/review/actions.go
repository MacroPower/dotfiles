package review

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

// startOne says what the caller does with the one AGENT line of a command.
const startOne = "Start the agent of the AGENT line, and pass each field of its object to the Agent tool as it" +
	" stands."

// ended reports whether the run has nothing left to do.
func (r *run) ended() (bool, error) {
	if len(r.st.inState(unsettledStates...)) > 0 || len(r.st.find("", nil, unsettledAsks...)) > 0 {
		return false, nil
	}

	rows, err := r.unheld()

	return len(rows) == 0, err
}

// asksCommand returns the form of the asks command that fits the number of
// open asks.
func (st *state) asksCommand() string {
	if len(st.open()) > wholeAsks {
		return "`" + program + " asks --short`"
	}

	return "`" + program + " asks`"
}

// askAgain returns what an action that starts tasks adds while the user is
// answering.
func (st *state) askAgain() string {
	if !st.answering() {
		return ""
	}

	return " Then run " + st.asksCommand() + " again in the same turn."
}

// stopAction returns the action while a usage limit or an expired login
// stops the launches of the run, or an empty text. The check of a usage
// limit needs a login, so the login comes first.
func (r *run) stopAction() string {
	steps := r.skill.Reference("resume.md") + " gives the steps."

	if login := r.st.ExpiredLogin; login != nil {
		return "Do not start an agent, because an expired login stopped an agent with the error `" + login.Text +
			"`. When the user has not signed in since that error, ask the user to run `/login`, and end the turn." +
			" After the user signs in, run `" + program + " next --signed-in`, and take its action. " + steps
	}

	limit := r.st.UsageLimit
	if limit == nil {
		return ""
	}

	model := ""
	if limit.Model != "" {
		model = " on the model " + limit.Model
	}

	return "Do not start an agent, because a usage limit stopped an agent with the error `" + limit.Text +
		"`. Tell the user. After the limit resets, start one agent" + model + " that uses no tool and replies `ok`." +
		" When it replies, run `" + program + " next --usage-reset`, and take its action. When the limit stops the" +
		" agent as well, wait and check again. " + steps
}

// action returns what the caller does next, from the state of the run.
// [run.printAction] adds the pause of the run to the text.
//
// While the user is not answering, the caller asks only when no task is
// inflight and no task can start. So a run reviews every task that it can
// while the user is away. While the user is answering, the caller starts
// each task that can start and then asks again, whether or not a task is
// inflight.
//
// After a usage limit or an expired login stopped an agent, no agent can
// start. The caller then takes the action of [run.stopAction]. While the
// user is answering, the caller asks first.
//
// While the run is paused, no task can start. A launch that a usage limit
// or an expired login stopped started before the pause, so its agent still
// starts again after the cause ends.
func (r *run) action() (string, error) {
	st := r.st
	stopped := len(st.stopped())
	stop := r.stopAction()

	canStart, err := r.canStart()
	if err != nil {
		return "", err
	}

	if (stopped > 0 || canStart) && (stop == "" || !st.answering()) {
		if stop != "" {
			return stop, nil
		}

		return "Run `" + program + " next`, and start one agent per AGENT line that it prints." + st.askAgain(), nil
	}

	running := len(st.inState(stateInflight)) - stopped
	if running > 0 && !st.answering() {
		agents := "agents run"
		if running == 1 {
			agents = "agent runs"
		}

		return fmt.Sprintf("End the turn. %d %s, and the notification of each agent wakes you.", running, agents), nil
	}

	if n := len(st.open()); n > 0 {
		then := "pass its questions to AskUserQuestion"
		if n > wholeAsks {
			then = "take the action that it prints"
		}

		return "ask: run " + st.asksCommand() + ", and " + then + ".", nil
	}

	if accepted := st.find("", nil, askAccepted); len(accepted) > 0 {
		return fmt.Sprintf(
			"File the task of each accepted issue ask (%s) with `%s file <id>...`. `%s status` prints the title, the"+
				" type, and the description file of each, and %s gives the steps.",
			strings.Join(ids(accepted), ", "), program, program, r.skill.Reference("issues.md"),
		), nil
	}

	if st.Paused {
		ended, err := r.ended()
		if err != nil {
			return "", err
		}

		if !ended {
			return "Tell the user that no agent runs and that the rest of the queue waits for the end of the pause." +
				" Then end the turn.", nil
		}
	}

	return "The run has ended. Write the report.", nil
}

// batchAction returns the next step after a command that can run in the
// middle of a batch.
//
// While an ask of the batch that the asks command printed last is open,
// the action of the run can send the caller to asks. That command prints
// the ask again, so the caller records the rest of the dialog first. The
// batch holds every open ask, and one dialog can leave some of them open,
// such as when they need more than one dialog or the user left a question
// unanswered. So after the dialog, the status command gives the action of
// the run.
func (r *run) batchAction() (string, error) {
	if slices.ContainsFunc(r.st.open(), func(a *ask) bool { return slices.Contains(r.st.Batch, a.ID) }) {
		return "Record the answer to each other question of the dialog. After the last one, run `" + program +
			" status`, and take its action.", nil
	}

	return r.action()
}

// elsewhere reports whether another session than the one of this command
// holds the run.
func (st *state) elsewhere() bool {
	mine := runs.Session()

	return mine != "" && st.Session != "" && st.Session != mine
}

// orphaned reports whether the run has inflight tasks of another session.
// The agents of that session end with it, so no notification comes for
// them.
func (st *state) orphaned() bool {
	return st.elsewhere() && len(st.inState(stateInflight)) > 0
}

// statusAction returns what the caller does next, when another session can
// hold the run.
//
// The agents of another session ended with it, so the caller continues
// each inflight task before it takes the action of the run. That action
// waits for a notification that never comes. No agent can start during a
// usage limit or with an expired login, so the caller first takes the
// steps for a recorded one.
func (r *run) statusAction() (string, error) {
	if !r.st.orphaned() {
		return r.action()
	}

	if stop := r.stopAction(); stop != "" {
		return stop, nil
	}

	then, err := r.action()

	return "Another session started the inflight tasks. When that session has ended, run `" + program +
		" step <ref>` for each of them, and start the agent that it prints, as " + r.skill.Reference("resume.md") +
		" says. Then: " + then, err
}

// lowDisk returns the instruction to free space when the disk has fewer
// than floor GB free, or an empty text. free is a count of bytes, and a GB
// is 2^30 bytes.
func lowDisk(floor int, free uint64) string {
	gb := free >> 30
	if floor <= 0 || gb >= uint64(floor) {
		return ""
	}

	return fmt.Sprintf(
		"The disk has %d GB free, less than the floor of %d GB. Free space first, as the Disk rule of SKILL.md says."+
			" Then: ", gb, floor,
	)
}

// printAction prints the ACTION line with the text that next returns.
//
// Every ACTION line comes from this function. After a compaction, the line
// can be all that the caller knows of the run. So each line of a paused
// run names the pause and the command that ends it. After the skill
// changes, each line also starts with the instruction to read SKILL.md
// again, because the action can name a command that the caller does not
// know. Each line of a run that has not ended also names a low disk,
// because the builds of the agents fail on a full disk.
func (r *run) printAction(next func() (string, error)) error {
	text, err := next()
	if err != nil {
		return err
	}

	// The build caches of the agents lie in the home directory.
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("finding the home directory: %w", err)
	}

	free, err := freeSpace(home)
	if err != nil {
		return err
	}

	paused, low := r.st.Paused, lowDisk(r.st.Config.diskFloor(), free)

	if paused || low != "" {
		ended, err := r.ended()
		if err != nil {
			return err
		}

		if ended {
			paused, low = false, ""
		}
	}

	if paused {
		text = "The run is paused, so `" + program + " next` does not start a task. When the user asks to continue the" +
			" run, run `" + program + " resume`. Until then: " + text
	}

	reread, err := r.skill.Reread(r.st.Loaded, runs.Session())
	if err != nil {
		return fmt.Errorf("finding the version of the skill: %w", err)
	}

	r.printf("ACTION %s%s%s", reread, low, text)

	return nil
}

// text returns an action that does not depend on the state of the run.
func text(action string) func() (string, error) {
	return func() (string, error) { return action, nil }
}
