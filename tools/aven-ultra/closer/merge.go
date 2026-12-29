package closer

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

// proposal returns one repository in which a landing proposed the task. An
// empty name stands for the repository of the run. command is the command
// that needs the proposal.
func (r *run) proposal(t *task, ref, name, command string) (*place, error) {
	where := "the repository " + cmp.Or(name, r.repo)

	if name != "" {
		entry := t.Repos[name]

		if entry == nil {
			return nil, fmt.Errorf(
				"%s does not change the repository %s. The other repositories of %s are %s",
				ref, name, ref, cmp.Or(strings.Join(slices.Sorted(maps.Keys(t.Repos)), " "), noneSet),
			)
		}

		if entry.Merged != "" {
			return nil, fmt.Errorf("the pull request of %s in %s merged already", ref, where)
		}
	}

	places, err := r.places(t, ref)
	if err != nil {
		return nil, err
	}

	p := places[slices.IndexFunc(places, func(p *place) bool { return p.name == name })]
	if !p.proposed() {
		return nil, fmt.Errorf(
			"the landing of %s proposed no pull request in %s, because the branch of %s there held no change. The %s command"+
				" takes the repository of a REPO line or of the RESULT line of that landing",
			ref,
			where,
			ref,
			command,
		)
	}

	return p, nil
}

// proposed returns the task of a command that takes only a proposed task.
// Only a landing that proposes a pull request sets a task to proposed. With
// approved, the command also takes an approved task.
func (st *state) proposed(ref, command string, approved bool) (*task, error) {
	t, err := st.held(ref)
	if err != nil || t.State == stateProposed || (approved && t.State == stateApproved) {
		return t, err
	}

	takes := "a proposed task"
	if approved {
		takes += " or an approved task"
	}

	return nil, fmt.Errorf(
		"%s is %s, and the %s command takes only %s. A landing with the result PR sets its task to proposed",
		ref, t.State, command, takes,
	)
}

// opened records the push and the pull request of a proposed task. A
// landing after a relaunch can add commits to the branch of a pull request
// that the task records. So the caller runs the command again after each
// push.
func (r *run) opened(ref, url, name string) error {
	unpushed := false

	err := r.change(func() error {
		t, err := r.st.proposed(ref, "opened", false)
		if err != nil {
			return err
		}

		p, err := r.proposal(t, ref, name, "opened")
		if err != nil {
			return err
		}

		p.record.PR, p.record.Pushed = url, true

		unpushed, err = r.waitsForPush([]string{ref})

		return err
	})
	if err != nil {
		return err
	}

	where := ""
	if name != "" {
		where = " in " + name
	}

	r.printf("%s proposed%s %s", ref, where, url)

	if unpushed {
		return r.printAction(fmt.Sprintf(
			"Push the next branch of %s and open its pull request, as %s says. %s status names the branch.",
			ref, r.skill.Reference("repositories.md"), program,
		))
	}

	return r.printAction(fmt.Sprintf(
		"Tell the user that %s waits for its merge. After it merges, take the merge steps of %s.",
		url, r.skill.Reference("pull-requests.md"),
	))
}

// pinHint returns what the merged command says about each pin to a commit
// that a merge made.
//
// The commit of a task branch in another repository reaches a remote only
// through the merge of its pull request. So the agents keep each pin in the
// repository of the run to a commit of such a repository at its old value,
// and a sync after the merges moves each such pin.
func (r *run) pinHint(t *task, ref string) string {
	var names, commits []string

	for _, name := range slices.Sorted(maps.Keys(t.Repos)) {
		if commit := t.Repos[name].Merged; commit != "" {
			names = append(names, name)
			commits = append(commits, fmt.Sprintf(
				"The branch %s of %s held the merge at %s when the run recorded it.",
				r.st.Config.Repos[name].Base,
				name,
				commit,
			))
		}
	}

	return fmt.Sprintf(
		"When the change of the task in %s needs a pin to a commit of %s, such as a flake input, sync the task so that each"+
			" such pin names a commit that holds the merge: %s args %s --sync '<each merged commit and each pin to move>'. %s"+
			" Land the task after its launch ends approved or landable.",
		r.repo,
		strings.Join(names, " or "),
		program,
		ref,
		strings.Join(commits, " "),
	)
}

// merger is one merged command.
type merger struct {
	*run

	t   *task
	p   *place
	ref string

	// name is the other repository of the --repo flag.
	name string

	// commit is the commit of the base branch of the other repository.
	commit string

	// rest holds the repositories whose pull request the task still waits
	// for.
	rest []*place

	force bool

	// approved says whether the task waits for its landing, and landed says
	// whether the command landed the task.
	approved bool
	landed   bool
}

// merged records that a pull request of a task merged. The command deletes
// the task branch there, and the task lands when every pull request of the
// task merged.
//
// A landing sets its task to approved before it waits for the landing lock.
// It reads the worktrees and the branches of the task while it holds the
// lock. So the command takes an approved task only while it holds that
// lock. A proposed task has no landing, so the command takes it while a
// landing of another task holds the lock.
func (r *run) merged(ref, name string, force bool) error {
	m := &merger{run: r, ref: ref, name: name, force: force}

	unlock, free, err := runs.TryLock(filepath.Join(r.dir, landLock))
	if err != nil {
		return fmt.Errorf("locking the landings: %w", err)
	}

	defer unlock()

	err = r.change(func() error { return m.merge(free) })
	if err != nil {
		return err
	}

	return m.report()
}

// merge records the merge. free says whether the command holds the landing
// lock.
func (m *merger) merge(free bool) error {
	var err error

	// The landing of a relaunch leaves its task approved. The pull request
	// of another repository can merge before the run records the merge, and
	// that landing then ends in EMPTY in that repository. So the command
	// records the merge of another repository for an approved task too.
	m.t, err = m.st.proposed(m.ref, "merged", m.name != "")
	if err != nil {
		return err
	}

	m.approved = m.t.State == stateApproved
	if m.approved && !free {
		return fmt.Errorf(
			"%s is approved, and a landing holds the landing lock of the run. A landing of %s can run or wait for that lock,"+
				" and it reads the worktree and the branch of %s in %s, which the merged command removes. The command changed"+
				" nothing. Run it again when no landing runs",
			m.ref,
			m.ref,
			m.ref,
			m.name,
		)
	}

	m.p, err = m.proposal(m.t, m.ref, m.name, "merged")
	if err != nil {
		return err
	}

	err = m.checkOrder()
	if err != nil {
		return err
	}

	has, err := m.checkChange()
	if err != nil {
		return err
	}

	changed, err := m.removeWorktree()
	if err != nil {
		return err
	}

	// The command deletes the branch before the aven task is done, as in a
	// landing that commits. A command that fails between the two steps then
	// leaves a task without a branch, and the next merged command finishes
	// it.
	if has {
		err = m.deleteBranch(changed)
		if err != nil {
			return err
		}
	}

	return m.settle()
}

// checkOrder refuses the pull request of the repository of the run while
// another pull request of the task waits for its merge. The change of the
// repository of the run can depend on the change of each other repository,
// such as with a pin to a commit. So its pull request merges last, and the
// run records its merge last.
func (m *merger) checkOrder() error {
	if m.name != "" {
		return nil
	}

	names, err := m.waiting()
	if err != nil || len(names) == 0 {
		return err
	}

	return fmt.Errorf(
		"the pull request of %s in %s merges after the pull requests of %s in the other repositories, because its change can"+
			" depend on theirs, such as with a pin to a commit. The run records no merge in %s yet. Record the merge of each"+
			" of them first with merged %s --repo NAME. The command changed nothing",
		m.ref,
		m.p.main,
		m.ref,
		strings.Join(names, " "),
		m.ref,
	)
}

// waiting returns the names of the other repositories whose pull request
// the task waits for. It also sets rest.
func (m *merger) waiting() ([]string, error) {
	places, err := m.places(m.t, m.ref)
	if err != nil {
		return nil, err
	}

	m.rest = slices.DeleteFunc(places, func(p *place) bool { return !p.proposed() })

	var names []string

	for _, p := range m.rest {
		if p.name != "" {
			names = append(names, p.name)
		}
	}

	return names, nil
}

// checkChange refuses a merge whose change the base branch lacks. It
// reports whether the branch of the task exists, because a task without a
// branch has no change to compare. It also reads the commit of the base
// branch of another repository, which holds the merge here.
func (m *merger) checkChange() (bool, error) {
	p := m.p

	has, err := branchExists(p.clone, p.branch)
	if err != nil {
		return false, err
	}

	if has && !m.force {
		held, err := holds(p.clone, p.base, p.branch)
		if err != nil {
			return false, err
		}

		if !held {
			return false, fmt.Errorf(
				"%s lacks the change of %s. A merge of %s into %s has a conflict or changes a file, and so does a merge into each"+
					" commit that %s gained after the fork of %s. The command changed nothing. Bring the merged pull request into"+
					" %s first, such as with a pull while the main checkout %s has %s checked out. Pass --force when the pull"+
					" request merged with commits that %s lacks",
				p.base,
				m.ref,
				p.branch,
				p.base,
				p.base,
				p.branch,
				p.base,
				p.main,
				p.base,
				p.branch,
			)
		}
	}

	if m.name != "" {
		m.commit, err = git(p.clone, "rev-parse", p.base)
	}

	return has, err
}

// removeWorktree removes the worktree of an approved task in the
// repository. The relaunch of the task gave it that worktree again, and the
// worktree keeps the branch. The base branch holds the change of the
// branch, so the command removes the worktree, unless it holds a change
// that the branch lacks. The function returns what the command changed so
// far.
func (m *merger) removeWorktree() (string, error) {
	const nothing = "changed nothing"

	path := m.p.worktree
	if !m.approved || !exists(path) {
		return nothing, nil
	}

	dirty, err := uncommitted(path)
	if err != nil {
		return "", err
	}

	if dirty != "" {
		return "", fmt.Errorf(
			"the worktree %s of %s holds changes that the branch %s lacks, so the command changed nothing:\n%s\nCommit or"+
				" delete them, and run the command again",
			path,
			m.ref,
			m.p.branch,
			dirty,
		)
	}

	out, removed, err := proc.Try(m.p.clone, "git", "worktree", "remove", path)
	if err != nil {
		return "", err //nolint:wrapcheck // the error names the command
	}

	if !removed {
		return "", fmt.Errorf(
			"git cannot remove the worktree %s, so the command changed nothing:\n%s\nRepair the cause that git names, and run"+
				" the command again",
			path,
			strings.TrimSpace(out.Stderr),
		)
	}

	return fmt.Sprintf("removed the worktree %s and %s else", path, nothing), nil
}

// deleteBranch deletes the branch of the pull request.
//
// The landing that proposed the task can fail to remove the worktree of the
// task, which then keeps the branch. A directory that git no longer lists as
// a worktree keeps no branch, and neither does a worktree on another branch.
// git acts on the worktrees of the repository that it runs in, so the hint
// names the work clone.
func (m *merger) deleteBranch(changed string) error {
	p := m.p

	out, deleted, err := proc.Try(p.clone, "git", "branch", "-q", "-D", p.branch)
	if err != nil || deleted {
		return err //nolint:wrapcheck // the error names the command
	}

	listed, _, err := listedWorktrees(p.clone)
	if err != nil {
		return err
	}

	hint := fmt.Sprintf(
		"A worktree that has %s checked out keeps the branch. Check out another branch there, and run the command again",
		p.branch,
	)

	if listed[realPath(p.worktree)] == p.branch {
		hint = fmt.Sprintf(
			"The landing that proposed %s did not remove its worktree %s, which keeps the branch. Remove the worktree with %s in"+
				" the clone %s, and repair the cause that git names when it fails. Then run the command again",
			m.ref,
			p.worktree,
			proc.Join("git", "worktree", "remove", "--force", p.worktree),
			p.clone,
		)
	}

	return fmt.Errorf(
		"git cannot delete the branch %s, so the command %s:\n%s\n%s",
		p.branch,
		changed,
		strings.TrimSpace(out.Stderr),
		hint,
	)
}

// settle records the merge of another repository, and it lands the task
// when every pull request of the task merged.
//
// The landing proposed no pull request in a repository whose branch held no
// change, and the worktree and the branch of the task remain there until
// the task lands. An approved task waits for its landing, which proposes
// the rest of the task.
func (m *merger) settle() error {
	if m.name != "" {
		m.p.other.Merged = m.commit
	}

	_, err := m.waiting()
	if err != nil {
		return err
	}

	m.landed = !m.approved && (m.name == "" || len(m.rest) == 0)
	if !m.landed {
		return nil
	}

	err = m.setStatus(m.ref, statusDone)
	if err != nil {
		return err
	}

	m.t.State = stateLanded

	places, err := m.places(m.t, m.ref)
	if err != nil {
		return err
	}

	for _, p := range places {
		if p.proposed() {
			continue
		}

		err = m.clearWork(p, stateLanded, owns(m.dir, m.ref))
		if err != nil {
			return err
		}
	}

	return nil
}

// report prints what follows the merge. The text about the pins waits for
// the merge of each other pull request, so that one sync moves every pin.
func (m *merger) report() error {
	if m.name != "" {
		m.printf("%s merged in %s", m.ref, m.name)
	}

	var others []string

	for _, p := range m.rest {
		if p.name != "" {
			others = append(others, p.name)
		}
	}

	land := fmt.Sprintf("%s land %s --next", program, m.ref)

	switch {
	case m.landed:
		return m.reportLanded()
	case m.approved && len(others) > 0:
		m.printf(
			"%s stays approved, and it waits for the merge of its pull requests in %s. Land the task again: %s",
			m.ref, strings.Join(others, " "), land,
		)

	case m.approved:
		m.printf("%s stays approved. %s Otherwise land the task again: %s", m.ref, m.pinHint(m.t, m.ref), land)
	case len(others) > 0:
		m.printf("%s waits for the merge of its pull requests in %s", m.ref, strings.Join(others, " "))
	default:
		return m.reportLast()
	}

	return nil
}

// reportLanded prints what follows the last merge of a task.
func (m *merger) reportLanded() error {
	err := m.dropScratch(m.ref)
	if err != nil {
		return err
	}

	m.printf("%s landed", m.ref)

	if m.name != "" {
		// The task proposed no pull request in the repository of the run, so
		// no pin there names the commit that the merge made.
		m.printf(
			"The task proposed no pull request in %s. %s The sync starts the landed task again",
			m.repo, m.pinHint(m.t, m.ref),
		)
	}

	return m.printAction(
		"Run " + program + " next, because the merge frees the files of the task and each task that comes after it.",
	)
}

// reportLast prints what follows when the task waits only for the pull
// request of the repository of the run. The user can merge that pull
// request early, and a fix can revert the change there. The base branch
// then holds the change of the branch, and the merged command lands the
// task.
func (m *merger) reportLast() error {
	own, pins := m.rest[0], m.pinHint(m.t, m.ref)

	has, err := branchExists(own.clone, own.branch)
	if err != nil {
		return err
	}

	if has {
		has, err = holds(own.clone, own.base, own.branch)
		if err != nil {
			return err
		}
	}

	if !has {
		m.printf(
			"The pull request of %s in %s waits for its merge. %s Otherwise ask the user to merge that pull request",
			m.ref, m.repo, pins,
		)

		return nil
	}

	named := ""
	if own.record.PR != "" {
		named = " " + own.record.PR
	}

	m.printf(
		"%s holds the change of the branch %s of %s in %s. So the pull request%s of the task there merged, or the task no"+
			" longer changes %s. %s Otherwise run %s merged %s, which lands the task",
		own.base,
		own.branch,
		m.ref,
		m.repo,
		named,
		m.repo,
		pins,
		program,
		m.ref,
	)

	return nil
}
