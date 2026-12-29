package closer

import (
	"errors"
	"fmt"
	"strings"
)

// squash is the part of a landing that commits the task on the base branch.
type squash struct {
	*landing

	// place is the repository of the run.
	place *place

	// head is the commit of the main checkout before the squash.
	head string
}

// commit ends a landing that commits the task on the base branch. The main
// checkout gets the task branch as one commit with the message of the task.
// The worktree and the branch go, and the task lands. The function reports
// whether git removed the worktree, git deleted the branch, and aven set
// its task to done.
func (l *landing) commit() (bool, error) {
	head, err := git(l.repo, "rev-parse", "HEAD")
	if err != nil {
		return false, err
	}

	s := &squash{landing: l, place: l.places[0], head: head}

	err = s.stage()
	if err != nil {
		return false, err
	}

	err = s.record()
	if err != nil {
		return false, err
	}

	return s.settle()
}

// rollback restores the main checkout to the commit before the squash.
//
// git clean fails on a directory that it cannot remove, such as an empty
// directory that the sandbox of a Claude Code session protects in the main
// checkout. git status does not list an empty directory. git clean also
// fails on each mount point of the Linux sandbox, which [uncommitted]
// leaves out. So a failed git clean ends the command only when
// [uncommitted] still lists a change.
func (s *squash) rollback() error {
	_, err := passes(s.repo, "update-ref", "-d", squashRef(s.place.branch))
	if err != nil {
		return err
	}

	_, _, err = gitUnlocked(s.repo, "reset", "-q", "--hard", s.head)
	if err != nil {
		return err
	}

	_, _, err = gitUnlocked(s.repo, "clean", "-qfd")
	if err == nil {
		return nil
	}

	dirty, checked := uncommitted(s.repo)
	if checked == nil && dirty == "" {
		return nil
	}

	return errors.Join(err, checked)
}

// unrestored returns the text about a main checkout that rollback did not
// restore.
func (s *squash) unrestored(err error) string {
	return fmt.Sprintf(
		"the landing did not restore the main checkout, which still holds the changes of %s:\n%v", s.place.branch, err,
	)
}

// restore restores the main checkout before the landing fails. why says
// what failed. When another git process holds the lock file of the index
// for [lockWait], the landing ends with LOCKED, and its output says that
// the main checkout still holds the changes of the task branch.
func (s *squash) restore(why string) error {
	err := s.rollback()
	if err == nil {
		return nil
	}

	lock := heldLock(err.Error())
	if lock == "" {
		return err
	}

	f := s.facts(s.place)
	f.lock, f.unrestored = lock, true

	return s.fail(codeLocked, why+"\n"+s.unrestored(err), f)
}

// lockedOut ends a landing whose git command failed on the lock file of the
// index. git takes the lock file before it changes the index, so the failed
// command changed nothing. The main checkout can still hold the changes of
// an earlier step, and the landing then restores it first.
func (s *squash) lockedOut(lock, detail string) error {
	dirty, err := uncommitted(s.repo)
	if err == nil && dirty != "" {
		err = s.restore(detail)
	}

	if err != nil {
		return err
	}

	f := s.facts(s.place)
	f.lock = lock

	return s.fail(codeLocked, detail, f)
}

// git runs a git command in the main checkout. The command runs again while
// another git process holds the lock file of the index. When the lock file
// remains, the landing ends with LOCKED.
func (s *squash) git(args ...string) (string, error) {
	out, lock, err := gitUnlocked(s.repo, args...)
	if lock != "" {
		return "", s.lockedOut(lock, strings.TrimRight(err.Error(), "\n "))
	}

	return strings.TrimSpace(out.Stdout), err
}

// stage stages the squash of the task branch in the main checkout. The task
// branch lives in the work clone, so the main checkout first gets its
// commits under a ref of its own.
func (s *squash) stage() error {
	branch := s.place.branch
	ref := squashRef(branch)

	_, err := s.git(
		"fetch", "-q", "--no-tags", "--no-write-fetch-head", s.place.clone, "+"+headRefs+branch+":"+ref,
	)
	if err != nil {
		return err
	}

	step, lock, err := s.unlockedStep("squash", s.repo, "git", "merge", "--squash", ref)

	switch {
	case err != nil:
		return err
	case lock != "":
		return s.lockedOut(lock, step.tail())
	case !step.passed():
		err = s.restore("the squash failed, see " + step.log)
		if err != nil {
			return err
		}

		return s.fail(codeConflict, step.tail(), s.facts(s.place))
	}

	empty, err := passes(s.repo, "diff", "--cached", "--quiet")
	if err != nil {
		return err
	}

	if empty {
		return s.emptied(s.place, s.place.own, "", false)
	}

	return nil
}

// record commits the staged squash and records the commit in the run.
//
// A commit hook can change the index of the main checkout, so the commit can
// record another tree than the squash staged. A hook once emptied the index
// during a commit. A hook can also stage a file on purpose, such as a
// generated file that the change of the task alters, and it stages the file
// again on a second attempt. So the landing keeps the first commit when it
// records the staged tree, or when its tree holds every path of the staged
// tree and differs from it only in paths that the squash did not change.
// Otherwise it restores the index and commits a second time. It keeps the
// second commit by the same rules, and also when its tree holds every path
// of the staged tree and matches the tree of the first commit.
func (s *squash) record() error {
	want, err := s.git("write-tree")
	if err != nil {
		return err
	}

	squashed, err := treeChanges(s.repo, s.head, want)
	if err != nil {
		return err
	}

	first := ""

	for attempt := 1; ; attempt++ {
		err = s.tryCommit()
		if err != nil {
			return err
		}

		got, err := git(s.repo, "rev-parse", "HEAD^{tree}")
		if err != nil {
			return err
		}

		if got == want {
			break
		}

		parent, err := git(s.repo, "rev-parse", "HEAD~1")
		if err != nil {
			return err
		}

		onHead := parent == s.head

		hooked, err := treeChanges(s.repo, want, got)
		if err != nil {
			return err
		}

		if onHead && keepsTree(hooked, squashed, got == first) {
			break
		}

		first = got

		if !onHead || attempt == 2 {
			return s.mismatch(want)
		}

		for _, args := range [][]string{{"reset", "-q", "--soft", s.head}, {"read-tree", want}} {
			_, err = s.git(args...)
			if err != nil {
				return err
			}
		}
	}

	return s.recordCommit()
}

// keepsTree reports whether the landing keeps a commit that records another
// tree than the squash staged. hooked holds the changes of the hook to the
// staged tree, and squashed holds the changes of the squash. repeated says
// whether the first attempt recorded the same tree.
func keepsTree(hooked, squashed map[string]string, repeated bool) bool {
	shared := false

	for path, status := range hooked {
		if status == "D" {
			return false
		}

		_, changed := squashed[path]
		shared = shared || changed
	}

	return repeated || !shared
}

// mismatch ends a landing whose commits do not record the staged tree.
func (s *squash) mismatch(want string) error {
	why := "the commit did not record tree " + want

	err := s.restore(why)
	if err != nil {
		return err
	}

	return s.fail(codeTreeMismatch, why, s.facts(s.place))
}

// tryCommit runs git commit one time under the step timeout.
//
// git commit takes the lock file of the index before it runs a hook, so the
// commit runs again while another git process holds that file. A commit that
// fails on the lock file prints that error first, and it exits with the
// status 128 of a fatal error of git. A commit whose hook fails exits with
// the status 1, so a lock file that the hook names does not count.
func (s *squash) tryCommit() error {
	const fatal = 128

	var step *stepResult

	lock, err := unlocked(func() (string, error) {
		var err error

		step, err = s.timed(stepCommit, stepCommit, s.repo, "git", "commit", "-F", s.place.message)
		if err != nil || step.status != fatal {
			return "", err
		}

		first, _, _ := strings.Cut(strings.TrimLeft(step.text(), "\n"), "\n")

		return heldLock(first), nil
	})
	if err != nil {
		return err
	}

	f := s.facts(s.place)
	f.step, f.log = stepCommit, step.log

	switch {
	case step.passed():
		return nil
	case step.stopped:
		detail := s.overran(stepCommit, step)

		// A process that the landing killed can leave a lock file of git in
		// the main checkout, and the rollback then fails. The landing still
		// prints its RESULT line.
		err = s.rollback()
		if err != nil {
			detail += "\n" + s.unrestored(err)
			f.unrestored = true
		}

		return s.fail(codeCommitTimeout, detail, f)

	case lock != "":
		return s.lockedOut(lock, step.tail())
	}

	err = s.restore("the commit failed, see " + step.log)
	if err != nil {
		return err
	}

	return s.failedStep(codeCommitFail, step, f)
}

// recordCommit records the commit of the task in the run. The base branch
// holds the commit from here on. So a landing that stops before the task
// lands leaves a record for [landing.landedCommit].
func (s *squash) recordCommit() error {
	commit, err := git(s.repo, "rev-parse", "HEAD")
	if err != nil {
		return err
	}

	err = s.change(func() error {
		s.st.Tasks[s.ref].Commit = commit

		return nil
	})
	if err != nil {
		s.printf("the run did not record the commit of this landing: %v", err)
	}

	return nil
}

// settle removes the worktree and the branch, sets the aven task to done,
// and sets the task to landed.
//
// git and aven can fail here, such as git with a locked worktree and aven
// with a locked database. A landing that stops at such a failure leaves an
// approved task, and no second landing can land that task. So the landing
// reports each failure and continues. git keeps the branch of a worktree
// that it did not remove, and the landing then reports both git commands.
//
// After the commit, the main checkout can hold a change that the commit did
// not record, such as a file that a commit hook left behind. Another landing
// of the task finds no change to commit. So the task still lands, and the
// landing then fails with the result POSTDIRTY.
func (s *squash) settle() (bool, error) {
	const landed = "The task landed"

	p, f := s.place, s.facts(s.place)

	dirty, err := uncommitted(s.repo)
	if err != nil {
		return false, err
	}

	_, err = passes(s.repo, "update-ref", "-d", squashRef(p.branch))
	if err != nil {
		return false, err
	}

	f.unremoved, err = s.removeWorktree(landed, p)
	if err != nil {
		return false, err
	}

	left := func(text string) func() (string, error) { return func() (string, error) { return text, nil } }

	deleted, err := s.finish(
		left(landed+", but its branch still exists. "+again), p.clone, "git", "branch", "-q", "-D", p.branch,
	)
	if err != nil {
		return false, err
	}

	closed, err := s.finish(
		left(landed+", but the aven task is still open. Run the aven command again."),
		s.repo, "aven", "edit", s.ref, "--status", statusDone,
	)
	if err != nil {
		return false, err
	}

	f.undeleted, f.open = !deleted, !closed

	err = s.change(func() error {
		s.st.Tasks[s.ref].State = stateLanded

		// The fixers of the running tasks merge the base branch of the work
		// clone, so that branch must hold the commit. The lock of the state
		// keeps the fetch apart from the sync of another command that changes
		// the run.
		_, err := s.finish(
			left(fmt.Sprintf(
				"%s, but the %s branch of the work clone lacks its commit. The next args or land command of %s updates that"+
					" branch.",
				landed,
				p.base,
				program,
			)),
			p.clone, append([]string{"git"}, baseFetch(s.repo, p.base)...)...,
		)

		return err
	})
	if err != nil {
		return false, err
	}

	err = s.dropScratch(s.ref)
	if err != nil {
		return false, err
	}

	commit, err := git(s.repo, "log", "-1", "--format=%h %s")
	if err != nil {
		return false, err
	}

	if dirty != "" {
		// The task landed, so the run does not count this landing among the
		// failed landings of the task.
		f.uncounted = true

		return false, s.fail(codePostDirty, fmt.Sprintf(
			"%s landed as %s, and the main checkout holds changes that the commit did not record:\n%s",
			s.ref,
			commit,
			dirty,
		), f)
	}

	s.landing.record(codeOK, "")

	f.code = codeOK

	err = s.printAction(f.action())
	if err != nil {
		return false, err
	}

	s.printf("RESULT %s %s %s", s.ref, codeOK, commit)

	// The flush writes the result to the output before next runs, so the
	// output keeps the result when the caller stops the command during next.
	return f.unremoved == "" && deleted && closed, s.flush()
}
