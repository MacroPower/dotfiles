package closer

import (
	"fmt"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
)

// propose ends a landing that proposes the task as pull requests. live
// holds each repository that the landing proposes, with the name of its
// pull request branch.
//
// The branch of the task takes that name in each of them. The landing
// removes the worktrees and keeps the branches for the push. The task waits
// as proposed for its pull requests to merge, and the merged command lands
// it.
//
// The program contacts no remote. The landing prints one REPO line per
// other repository, before the ACTION line, and the RESULT line last. Each
// line names the branch that the caller pushes and the base branch of the
// pull request. The RESULT line names the branch of the repository of the
// run, when the landing proposes the task there. Each line also gives the
// address of a pull request that the task records. The caller then reads
// the state of that pull request, and opens no second pull request while it
// is open. The task records that each branch waits for its push, until the
// opened command records the push.
//
// The landing can leave out the branch of the repository of the run, as
// [landing.keeps] says. It removes the worktree there too, and the task
// keeps the branch and the pull request there. The task records that the
// branch holds no change, so the status command does not ask for its push.
//
// The function reports whether git removed every worktree. Each branch has
// its name before those git commands run. So when one of them fails, the
// landing prints it, and the task still waits as proposed.
func (l *landing) propose(live []*place) (bool, error) {
	for _, p := range live {
		err := l.rename(p)
		if err != nil {
			return false, err
		}
	}

	removing := slices.Clone(live)
	if l.dropped != nil {
		removing = append(removing, l.dropped)
	}

	unremoved, finished := map[string]string{}, true

	for _, p := range removing {
		left, err := l.removeWorktree("The landing proposed the task", p)
		if err != nil {
			return false, err
		}

		unremoved[p.name] = left
		finished = finished && left == ""
	}

	urls := map[string]string{}

	err := l.change(func() error {
		t := l.st.Tasks[l.ref]
		t.State = stateProposed

		// A later landing that proposes the branch of the repository of the
		// run clears the record.
		t.Emptied = l.dropped != nil

		for _, p := range live {
			// A relaunch can add commits to the branch of a pull request that
			// the task records, so every landing waits for a push.
			record := t.record(p.name)
			record.Pushed = false
			urls[p.name] = record.PR
		}

		return nil
	})
	if err != nil {
		return false, err
	}

	l.record(codePR, "")

	f := l.facts(l.places[0])
	f.code, f.unremoved = codePR, unremoved[""]

	if l.dropped != nil {
		f.dropped = &droppedPull{branch: l.dropped.branch, url: l.st.Tasks[l.ref].PR}
	}

	result := fmt.Sprintf("RESULT %s %s", l.ref, codePR)

	for _, p := range live {
		line := fmt.Sprintf("head=%s base=%s path=%s", p.head, p.base, p.clone)
		if url := urls[p.name]; url != "" {
			line += " pr=" + url
		}

		if p.name == "" {
			f.head, f.url = p.head, urls[""]
			result = result + " " + line

			continue
		}

		l.printf("REPO %s %s", p.name, line)

		f.others = append(f.others, otherPull{
			name: p.name, clone: p.clone, worktree: p.worktree, head: p.head, url: urls[p.name],
			unremoved: unremoved[p.name],
		})
	}

	err = l.printAction(f.action())
	if err != nil {
		return false, err
	}

	l.printf("%s", result)

	return finished, l.flush()
}

// record returns the part of the task that records its branch in one
// repository.
func (t *task) record(name string) *proposalRecord {
	if name == "" {
		return &t.proposalRecord
	}

	return &t.Repos[name].proposalRecord
}

// rename gives the branch of the task in one repository the name of its
// pull request branch. Another command can create a branch with that name
// during the check, and the landing then fails.
func (l *landing) rename(p *place) error {
	if p.head == p.branch {
		return nil
	}

	out, renamed, err := proc.Try(p.clone, "git", "branch", "-m", p.branch, p.head)
	if err != nil {
		return err //nolint:wrapcheck // the error names the command
	}

	if !renamed {
		return l.fail(codeBranchTaken, strings.TrimSpace(out.Stderr), l.facts(p))
	}

	err = l.change(func() error {
		l.st.Tasks[l.ref].record(p.name).Branch = p.head

		return nil
	})
	p.branch = p.head

	return err
}
