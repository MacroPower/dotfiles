package closer

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
)

// The states of a pull request that the --pr flag of the leftover command
// takes.
const (
	prNone   = "none"
	prOpen   = "open"
	prClosed = "closed"
	prMerged = "merged"
)

// keptPrefix opens the name of the branch that keeps the commits of an
// earlier run as a reference.
const keptPrefix = "kept/"

var prStates = []string{prNone, prOpen, prClosed, prMerged}

// leftPlace is a repository where an earlier run can have left work for a
// task.
type leftPlace struct {
	// proposal is the branch of a pull request there that still exists, as
	// [run.leftBranches] records it, or nil.
	proposal *leftBranch

	name     string
	clone    string
	base     string
	worktree string
}

// in returns the words that name the clone of another repository.
func (p *leftPlace) in() string {
	return (&place{name: p.name, clone: p.clone}).in()
}

// leftPlaces returns the repositories where an earlier run can have left
// work for a task: the repository of the run, each other repository that
// the triage row of the task names, and each repository where the state
// records a pull request branch of the task. It leaves out a repository
// whose main checkout does not exist.
func (r *run) leftPlaces(ref string) ([]*leftPlace, error) {
	cfg := &r.st.Config

	entry := r.st.Left[ref]
	if entry == nil {
		entry = &leftWork{}
	}

	names := slices.Collect(maps.Keys(entry.Repos))

	if t := r.st.Tasks[ref]; t != nil {
		for name := range t.Repos {
			if cfg.Repos[name] != nil {
				names = append(names, name)
			}
		}
	}

	places := map[string]leftBranch{"": {Path: r.repo, Base: cfg.Base, Branch: entry.Branch, PR: entry.PR}}

	for _, name := range names {
		var place leftBranch

		if other := entry.Repos[name]; other != nil {
			place = *other
		}

		if held := cfg.Repos[name]; held != nil {
			place.Path, place.Base = held.Path, held.Base
		}

		places[name] = place
	}

	var found []*leftPlace

	for _, name := range slices.Sorted(maps.Keys(places)) {
		place := places[name]
		if !isDir(place.Path) {
			continue
		}

		clone, err := r.clone(place.Path, place.Base)
		if err != nil {
			return nil, err
		}

		p := &leftPlace{name: name, clone: clone, base: place.Base, worktree: r.workTree(place.Path, ref)}

		if place.Branch != "" {
			has, err := branchExists(clone, place.Branch)
			if err != nil {
				return nil, err
			}

			if has {
				p.proposal = &place
			}
		}

		found = append(found, p)
	}

	return found, nil
}

// describe describes the work that an earlier run left there. It names each
// branch, with the count of its commits that the base branch lacks, and the
// worktree.
func (p *leftPlace) describe(ref string) ([]string, error) {
	var found []string

	add := func(text, name string) error {
		n, err := ahead(p.clone, p.base, name)
		found = append(found, fmt.Sprintf("%s, %s ahead of %s", text, counted(n, "commit"), p.base))

		return err
	}

	name := taskBranch(ref)

	has, err := branchExists(p.clone, name)
	if err == nil && has {
		err = add("the branch "+name+p.in(), name)
	}

	if err != nil {
		return nil, err
	}

	if p.proposal != nil {
		// The earlier run records no pull request before the orchestrator
		// opens it, and the orchestrator might never have pushed the branch.
		text := "the branch " + p.proposal.Branch + p.in()
		if p.proposal.PR == "" {
			text += " that a landing proposed, with no recorded pull request"
		} else {
			text += " of the pull request " + p.proposal.PR
		}

		err = add(text, p.proposal.Branch)
		if err != nil {
			return nil, err
		}
	}

	if exists(p.worktree) {
		found = append(found, "the worktree "+p.worktree)
	}

	return found, nil
}

// leftovers describes the work that an earlier run left for tasks. It
// returns one line per task that has a branch or a worktree that the run
// does not own, as [owns] says. It also returns each place that holds the
// branch of a pull request.
func (r *run) leftovers(refs []string) ([]string, []*leftPlace, error) {
	var (
		found     []string
		proposals []*leftPlace
	)

	for _, ref := range refs {
		if owns(r.dir, ref) {
			continue
		}

		places, err := r.leftPlaces(ref)
		if err != nil {
			return nil, nil, err
		}

		var parts []string

		for _, p := range places {
			texts, err := p.describe(ref)
			if err != nil {
				return nil, nil, err
			}

			parts = append(parts, texts...)

			if p.proposal != nil {
				proposals = append(proposals, p)
			}
		}

		if len(parts) > 0 {
			found = append(found, ref+": "+strings.Join(parts, ", and "))
		}
	}

	return found, proposals, nil
}

// refuseLeftovers returns an error when an earlier run left work for one of
// the tasks. retry is the command that starts the tasks after the cleanup.
//
// A task that starts on the branch of an earlier run edits a tree that can
// sit far behind the base branch. Its landing then records the commits of
// the earlier run in the commit or the pull request of the task. A new
// attempt at a task whose branch belongs to a pull request also opens a
// second pull request beside the open one.
func (r *run) refuseLeftovers(refs []string, retry string) error {
	found, proposals, err := r.leftovers(refs)
	if err != nil || len(found) == 0 {
		return err
	}

	return fmt.Errorf(
		"these tasks have a branch or a worktree that this run did not create, and a run resumes only its own work. The"+
			" command started no task.\n%s\nMove the work of each task out of the way with %s leftover <ref>. That"+
			" command keeps each commit and each uncommitted change of the work. %sThen run %s %s",
		strings.Join(found, "\n"),
		program,
		prSteps(proposals),
		program,
		retry,
	)
}

// prSteps returns what a caller does before the leftover command moves the
// branches of pull requests. The program contacts no remote, so the caller
// reads each pull request and passes its state to the command. The text is
// empty when no branch belongs to a pull request.
func prSteps(proposals []*leftPlace) string {
	if len(proposals) == 0 {
		return ""
	}

	find, other := "", ""

	var bases []string

	for _, p := range proposals {
		if p.proposal.PR == "" {
			find = " For a branch with no recorded pull request, list its pull requests with" +
				" mcp__github__list_pull_requests, and set head to <owner>:<branch> and state to all. When the list is" +
				" empty, the branch has no pull request."
		}

		base := p.base
		if p.name != "" {
			base += " of " + p.name
			other = " For the branch of another repository, pass --pr NAME=STATE with the name of that repository in" +
				" place of --pr STATE."
		}

		bases = append(bases, base)
	}

	return fmt.Sprintf(
		"Before the command moves the branch of a pull request, read that pull request with"+
			" mcp__github__pull_request_read.%s Close an open pull request with mcp__github__update_pull_request, unless"+
			" the user asks you to keep it open. Then pass what you found to the command as --pr %s, or --pr %s.%s Before"+
			" you pass --pr merged, bring the merge into the local branch %s. The command closes the task when every pull"+
			" request of the task merged, because a merged task does not need a new attempt. ",
		find,
		strings.Join(prStates[:len(prStates)-1], ", --pr "),
		prMerged,
		other,
		strings.Join(unique(bases), " and "),
	)
}

// keptName returns the name of the branch that keeps the commits of an
// earlier run of a task. The name holds the ref and the date of today, such
// as kept/APP-7KQ9-20261114. A counter that starts at 2 makes a taken name
// free.
func keptName(repo, ref string) (string, error) {
	stem := keptPrefix + ref + "-" + time.Now().Format("20060102")
	name := stem

	for n := 2; ; n++ {
		taken, err := branchExists(repo, name)
		if err != nil || !taken {
			return name, err
		}

		name = fmt.Sprintf("%s-%d", stem, n)
	}
}

// mover moves the work of an earlier run of one task out of the way.
type mover struct {
	*run

	// states maps the name of a repository to the state of the pull request
	// there, as the --pr flags give it.
	states map[string]string
	ref    string
	places []*leftPlace

	// closing says whether every pull request of the task merged. Such a
	// task does not need a new attempt, so the command closes it.
	closing bool
}

// leftover moves the work that an earlier run left for a task out of the
// way. It keeps each commit and each uncommitted change of that work.
//
// It commits the uncommitted changes of the worktree, and it removes the
// worktree. Then it counts the commits of each branch, so the count
// includes that commit. It deletes each branch that holds no commit that
// the base branch lacks. It renames every other branch to the name of
// [keptName], and it names that branch in a note on the aven task.
func (r *run) leftover(ref string, states map[string]string) error {
	t, err := r.st.held(ref)
	if err != nil {
		return err
	}

	m := &mover{run: r, ref: ref, states: states}

	err = m.check()
	if err != nil {
		return err
	}

	// A merged task is done. The aven command comes before each change of
	// the branches and of the worktrees. So when it fails, a second run of
	// the command finds the work of the earlier run.
	if m.closing {
		err = r.setStatus(ref, statusDone)
		if err != nil {
			return err
		}
	}

	for _, p := range m.places {
		err = m.clear(p)
		if err != nil {
			return err
		}
	}

	delete(r.st.Left, ref)

	if m.closing {
		t.State = stateClosed

		r.printf("%s closed, because its pull request merged. The aven task is done", ref)

		return nil
	}

	r.printf("%s has no leftover work. A new attempt starts on a new branch from %s", ref, r.st.Config.Base)

	return nil
}

// check checks the --pr flags against the pull request branches of the
// task, and it checks each worktree. It changes nothing.
func (m *mover) check() error {
	found, proposals, err := m.leftovers([]string{m.ref})
	if err != nil {
		return err
	}

	if len(found) == 0 {
		return fmt.Errorf(
			"%s has no branch and no worktree of an earlier run, so the command changed nothing. A run resumes the branch"+
				" and the worktree that it created",
			m.ref,
		)
	}

	named := map[string]bool{}

	for _, p := range proposals {
		named[p.name] = true

		if m.states[p.name] == "" {
			return fmt.Errorf(
				"the command moves the branch of a pull request only with the --pr flag, and it changed nothing.\n%s\n%s",
				strings.Join(found, "\n"),
				strings.TrimSpace(prSteps(proposals)),
			)
		}
	}

	var extra []string

	for _, name := range slices.Sorted(maps.Keys(m.states)) {
		if !named[name] {
			extra = append(extra, cmp.Or(name, "the repository of the run"))
		}
	}

	if len(extra) > 0 {
		return fmt.Errorf(
			"%s has no branch that a landing proposed as a pull request in %s, so the command takes no --pr flag for it."+
				" The command changed nothing",
			m.ref,
			strings.Join(extra, " and "),
		)
	}

	m.closing = len(m.states) > 0

	for _, p := range proposals {
		if m.states[p.name] == prNone && p.proposal.PR != "" {
			return fmt.Errorf(
				"the earlier run recorded the pull request %s for the branch %s. Read that pull request, and pass its"+
					" state with --pr. The command changed nothing", p.proposal.PR, p.proposal.Branch,
			)
		}

		m.closing = m.closing && m.states[p.name] == prMerged
	}

	m.places, err = m.leftPlaces(m.ref)
	if err != nil {
		return err
	}

	return m.checkWorktrees()
}

// checkWorktrees refuses a directory at the path of a worktree that is not
// a worktree. git acts there on the repository that holds the directory, if
// any.
func (m *mover) checkWorktrees() error {
	for _, p := range m.places {
		if !exists(p.worktree) {
			continue
		}

		top, ok, err := proc.Try(p.worktree, "git", "rev-parse", "--show-toplevel")
		if err != nil {
			return err //nolint:wrapcheck // the error names the command
		}

		if !ok || realPath(strings.TrimSpace(top.Stdout)) != realPath(p.worktree) {
			return fmt.Errorf(
				"%s is not a git worktree, so the command changed nothing. Move the directory away, and run the command"+
					" again",
				p.worktree,
			)
		}
	}

	return nil
}

// clear moves the work in one repository out of the way.
func (m *mover) clear(p *leftPlace) error {
	if exists(p.worktree) {
		err := m.clearWorktree(p)
		if err != nil {
			return err
		}
	}

	names := []string{taskBranch(m.ref)}
	if p.proposal != nil {
		names = append(names, p.proposal.Branch)
	}

	for _, name := range names {
		has, err := branchExists(p.clone, name)
		if err == nil && has {
			err = m.clearBranch(p, name)
		}

		if err != nil {
			return err
		}
	}

	return nil
}

// clearWorktree commits the uncommitted changes of a worktree and removes
// the worktree. A commit of a detached HEAD belongs to no branch, so the
// removal of the worktree loses it. So a branch keeps such a commit.
func (m *mover) clearWorktree(p *leftPlace) error {
	dirty, err := uncommitted(p.worktree)
	if err != nil {
		return err
	}

	if dirty != "" {
		for _, args := range [][]string{{addArg, "-A"}, {"commit", "-q", "--no-verify", "-m", "wip"}} {
			_, err = git(p.worktree, args...)
			if err != nil {
				return err
			}
		}

		m.printf("committed the uncommitted changes of the worktree %s", p.worktree)
	}

	branch, err := git(p.worktree, "branch", "--show-current")
	if err == nil && branch == "" {
		err = m.keepDetached(p)
	}

	if err != nil {
		return err
	}

	_, err = git(p.clone, "worktree", "remove", p.worktree)
	if err != nil {
		return err
	}

	m.printf("removed the worktree %s", p.worktree)

	return nil
}

// keepDetached creates a branch for the commits of a detached HEAD.
func (m *mover) keepDetached(p *leftPlace) error {
	tip, err := git(p.worktree, "rev-parse", "HEAD")
	if err != nil {
		return err
	}

	n, err := ahead(p.clone, p.base, tip)
	if err != nil || n == 0 {
		return err
	}

	kept, err := keptName(p.clone, m.ref)
	if err != nil {
		return err
	}

	err = m.noteKept(p, kept, "It holds the commits of the detached HEAD of the worktree of that attempt.")
	if err != nil {
		return err
	}

	_, err = git(p.clone, "branch", kept, tip)
	if err != nil {
		return err
	}

	m.printf(
		"created the branch %s%s, which keeps the commits of the detached HEAD of the worktree, and added a note to the"+
			" aven task",
		kept,
		p.in(),
	)

	return nil
}

// clearBranch deletes a branch that holds no work, and it renames every
// other branch.
func (m *mover) clearBranch(p *leftPlace, name string) error {
	n, err := ahead(p.clone, p.base, name)
	if err != nil {
		return err
	}

	why := fmt.Sprintf("which held no commit that %s lacks", p.base)
	empty := n == 0

	if !empty && p.proposal != nil && name == p.proposal.Branch && m.states[p.name] == prMerged {
		// The base branch holds the change of a merged pull request even when
		// a squash gave it another commit.
		empty, err = holds(p.clone, p.base, name)
		if err != nil {
			return err
		}

		why = fmt.Sprintf("whose change %s holds", p.base)
	}

	if empty {
		_, err = git(p.clone, "branch", "-q", "-D", name)
		if err != nil {
			return err
		}

		m.printf("deleted the branch %s%s, %s", name, p.in(), why)

		return nil
	}

	kept, err := keptName(p.clone, m.ref)
	if err != nil {
		return err
	}

	err = m.noteKept(p, kept, fmt.Sprintf("It had the name %s before.", name))
	if err != nil {
		return err
	}

	_, err = git(p.clone, "branch", "-m", name, kept)
	if err != nil {
		return err
	}

	m.printf(
		"renamed the branch %s%s to %s, which keeps its %s as a reference, and added a note to the aven task",
		name, p.in(), kept, counted(n, "commit"),
	)

	return nil
}

// noteKept adds the note about a kept branch to the aven task. The
// implementer of a new attempt reads the note in its task file. A note of
// an earlier run can name the branch by its old name, so origin gives that
// name.
//
// The caller adds the note before it gives the branch its name. So a failed
// aven command leaves the work of the earlier run as it is, and a second
// run of the command finds that work.
func (m *mover) noteKept(p *leftPlace, kept, origin string) error {
	after := fmt.Sprintf("A new attempt starts on a new branch from %s.", p.base)
	if m.closing {
		after = "The pull request of that attempt merged, so the task is done."
	}

	return m.note(m.ref, fmt.Sprintf(
		"The branch %s of the clone %s holds an earlier attempt at this task. %s The branch stays as a reference only, so"+
			" do not merge it and do not rebase onto it. %s",
		kept,
		p.clone,
		origin,
		after,
	))
}
