package closer

import (
	"flag"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
)

var (
	// notingStates lists the states that the --note flag of the set command
	// applies to. The command adds the note to the aven task.
	notingStates = []string{stateNoted, stateClosed}

	// avenStatus maps the states of a task that ended to the aven status
	// that the set command sets.
	avenStatus = map[string]string{stateNoted: statusTodo, stateClosed: statusDone, stateLanded: statusDone}
)

// setupSet adds the flags of the set command.
func setupSet(fs *flag.FlagSet) func(*run, []string) error {
	remark := fs.String("flag", "", "a remark in `TEXT` that the status command prints")
	note := cli.Optional(fs, "note", "the note in `TEXT` that the command adds to the aven task. The states "+
		strings.Join(
			notingStates,
			" and ",
		)+" require it. A noted task takes the reason, such as its open findings, and"+
		" the command adds each branch of the task with its work clone and its pull request. A closed task takes the"+
		" evidence that closes it")

	return onRun(func(r *run, args []string) error {
		err := cli.CheckChoice(args[1], states)
		if err != nil {
			return fmt.Errorf("%w: the state %s is %w", cli.ErrUsage, args[1], err)
		}

		return r.set(args[0], args[1], *remark, *note)
	})
}

// set sets the state of a task and the status of its aven task. It refuses a
// task whose landing commits or proposes it, as [landing.claimed] says.
func (r *run) set(ref, state, remark string, given *string) error {
	noting := slices.Contains(notingStates, state)
	note := ""

	if given != nil {
		note = strings.TrimSpace(*given)
	}

	if noting && note == "" {
		return fmt.Errorf(
			"the state %s takes a note for the aven task. Pass --note TEXT with the reason, such as the open findings of a"+
				" noted task or the evidence that closes a task. The command changed nothing",
			state,
		)
	}

	if !noting && given != nil {
		return fmt.Errorf(
			"--note applies only to the states %s. The command changed nothing", strings.Join(notingStates, " and "),
		)
	}

	var places []*place

	err := r.change(func() error {
		t, err := r.st.held(ref)
		if err != nil {
			return err
		}

		unlock, err := r.refuseCommitting(ref, "set "+ref+" "+state)
		if err != nil {
			return err
		}

		defer unlock()

		places, err = r.places(t, ref)
		if err != nil {
			return err
		}

		// A failed aven command ends the command before it changes the run.
		err = r.setAven(ref, state, note, places)
		if err != nil {
			return err
		}

		t.State = state

		if remark != "" {
			t.Flags = append(t.Flags, remark)
		}

		if avenStatus[state] == "" {
			return nil
		}

		for _, p := range places {
			err = r.clearWork(p, state, owns(r.dir, ref))
			if err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return err
	}

	if slices.Contains(settledStates, state) {
		err = r.dropScratch(ref)
		if err != nil {
			return err
		}
	}

	r.printf("%s %s", ref, state)

	for _, p := range places {
		if state == stateClosed && p.record.PR != "" {
			r.printf("%s records the pull request %s, which the command did not close", ref, p.record.PR)
		}
	}

	for _, other := range r.st.refs(statePending) {
		if line := r.st.stuck(other); state == stateNoted && line != "" {
			r.printf("%s", line)
		}
	}

	return nil
}

// setAven sets the status of the aven task and adds the note. The status
// comes before the note. So when the note fails, a second run of the
// command sets the same status again, and the aven task gets one note.
func (r *run) setAven(ref, state, note string, places []*place) error {
	if status := avenStatus[state]; status != "" {
		err := r.setStatus(ref, status)
		if err != nil {
			return err
		}
	}

	if !slices.Contains(notingStates, state) {
		return nil
	}

	// The command keeps the branch of a noted task, and a later attempt
	// reads the note in its task file. The main checkout does not hold the
	// branch, so the note names the work clone.
	for _, p := range places {
		if state != stateNoted || !owns(r.dir, ref) {
			break
		}

		has, err := branchExists(p.clone, p.branch)
		if err != nil {
			return err
		}

		if !has {
			continue
		}

		note += fmt.Sprintf(
			"\n\nIn the work clone %s of %s, the branch %s holds the work of this attempt.", p.clone, p.main, p.branch,
		)
		if p.record.PR != "" {
			note += fmt.Sprintf(" The pull request of that branch is %s.", p.record.PR)
		}
	}

	return r.note(ref, note)
}

// clearWork removes the work of a task in one repository after the task
// settles or is noted.
//
// It removes only the work of the run, because the branch of an earlier run
// can hold commits that no other branch holds. mine says whether the run
// owns the work of the task, as [owns] says. The function removes the clean
// worktree of the task. When it removes the worktree of a closed task, it
// also deletes the branch. It deletes the branch of a landed task that has
// no worktree only when the base branch holds the change of the branch. It
// prints a line for each worktree and each branch that it keeps.
func (r *run) clearWork(p *place, state string, mine bool) error {
	gone := !exists(p.worktree)

	if !gone {
		dirty, err := uncommitted(p.worktree)

		switch {
		case !mine:
			r.printf("kept worktree %s, which this run did not create", p.worktree)

			return nil

		case err != nil:
			return err
		case dirty != "":
			r.printf("kept dirty worktree %s", p.worktree)

			return nil
		}

		_, err = git(p.clone, "worktree", "remove", p.worktree)
		if err != nil {
			return err
		}

		if state == stateClosed {
			_, err = git(p.clone, "branch", "-q", "-D", p.branch)

			return err
		}
	}

	if state != stateLanded || !mine {
		return nil
	}

	return r.dropLandedBranch(p)
}

// dropLandedBranch deletes the branch of a landed task. The base branch
// holds the change of such a task, so its branch holds no work that the
// removal loses.
func (r *run) dropLandedBranch(p *place) error {
	has, err := branchExists(p.clone, p.branch)
	if err != nil || !has {
		return err
	}

	where := ""
	if p.name != "" {
		where = " of " + p.clone
	}

	merged, err := holds(p.clone, p.base, p.branch)
	if err != nil {
		return err
	}

	if !merged {
		r.printf("kept the branch %s%s, whose change %s lacks", p.branch, where, p.base)

		return nil
	}

	out, deleted, err := proc.Try(p.clone, "git", "branch", "-q", "-D", p.branch)
	if err != nil {
		return err //nolint:wrapcheck // the error names the command
	}

	if !deleted {
		r.printf("kept the branch %s%s, which git cannot delete: %s", p.branch, where, strings.TrimSpace(out.Stderr))
	}

	return nil
}

// dropScratch deletes the scratch directory of a landed or closed task,
// because a later agent can download or build its files again. A failure
// prints a line and does not end the command, because the task has already
// settled. A task that never started has no scratch directory.
func (r *run) dropScratch(ref string) error {
	scratch := filepath.Join(r.taskDir(ref), scratchDir)

	// Go makes the directories of its module cache read-only, and rm cannot
	// delete a file in a read-only directory.
	_, _, err := proc.Try(r.repo, "chmod", "-R", "u+rwX", scratch)
	if err != nil {
		return err //nolint:wrapcheck // the error names the command
	}

	out, ok, err := proc.Try(r.repo, "rm", "-rf", scratch)
	if err != nil {
		return err //nolint:wrapcheck // the error names the command
	}

	if !ok {
		// rm prints one line per file that it cannot delete.
		cause, _, _ := strings.Cut(strings.TrimSpace(out.Stderr), "\n")
		r.printf("cannot delete the scratch directory %s: %s", scratch, cause)
	}

	return nil
}
