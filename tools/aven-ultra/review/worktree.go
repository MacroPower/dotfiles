package review

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
)

// largeFile is the size in KiB above which the scratch file of a reviewed
// task is deleted.
const largeFile = "+100k"

// errWorktree reports a worktree that git and the command cannot remove.
var errWorktree = errors.New("cannot remove the earlier worktree")

// exists reports whether a path exists.
func exists(path string) bool {
	_, err := os.Lstat(path) //nolint:gosec // a path of the run

	return !errors.Is(err, fs.ErrNotExist)
}

// taskDir returns the directory of a task in the run directory.
func (r *run) taskDir(ref string) string {
	return filepath.Join(r.dir, "tasks", ref)
}

// worktree returns the path of the throwaway checkout in which the agents
// of a task build and test. The directory lies outside the repository, so
// git does not list it as an untracked file of the main checkout. Its name
// holds the ref, because git names the record of a worktree after its
// directory.
func (r *run) worktree(ref string) string {
	return filepath.Join(r.taskDir(ref), "review-"+ref)
}

// clonePath returns the path of the work clone of the repository.
func (r *run) clonePath() string {
	return filepath.Join(r.records.WorkDir(r.repo), "repo.git")
}

// clone creates the work clone of the repository when it does not exist,
// and it sets the base branch of the clone to that of the main checkout.
//
// The agents build and test in a worktree of a bare clone of the
// repository. A sandboxed command cannot write the worktree records of the
// main checkout. It can write the directory of the run records, where the
// clone lies.
func (r *run) clone() error {
	path, base := r.clonePath(), r.st.Config.Base

	if !exists(filepath.Join(path, "HEAD")) {
		err := r.createClone(path, base)
		if err != nil {
			return err
		}
	}

	_, err := proc.Text(
		path, "git", "fetch", "-q", "--no-tags", "--no-write-fetch-head", r.repo,
		"+refs/heads/"+base+":refs/heads/"+base,
	)

	return err //nolint:wrapcheck // the error names the command
}

// createClone clones the repository to path. git clones into a directory
// of its own, and a rename then puts the clone at its path. So a command
// that stops during the clone does not leave a part of a clone at the
// path.
func (r *run) createClone(path, base string) error {
	parent := filepath.Dir(path)

	err := os.MkdirAll(parent, 0o755)
	if err != nil {
		return fmt.Errorf("creating the directory of the work clone: %w", err)
	}

	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())

	// The directory exists only when an earlier process with the same ID
	// stopped, and git reports it when the command cannot remove it.
	_ = os.RemoveAll(tmp) //nolint:errcheck // best effort

	_, err = proc.Text(
		parent, "git", "clone", "-q", "--bare", "--no-tags", "--single-branch", "--branch", base, r.repo, tmp,
	)
	if err != nil {
		return err //nolint:wrapcheck // the error names the command
	}

	err = os.Rename(tmp, path)
	if err == nil {
		return nil
	}

	_ = os.RemoveAll(tmp) //nolint:errcheck // best effort

	if exists(filepath.Join(path, "HEAD")) {
		// Another command created the clone during this one.
		return nil
	}

	return fmt.Errorf("creating the work clone: %w", err)
}

// addWorktree creates the worktree of a launch at the tip of the base
// branch. The worktree belongs to the work clone of the repository.
func (r *run) addWorktree(ref string) error {
	path := r.worktree(ref)

	removed, err := r.dropWorktree(ref)
	if err != nil {
		return err
	}

	if !removed {
		return fmt.Errorf("%w %s, so the command started no launch", errWorktree, path)
	}

	err = r.clone()
	if err != nil {
		return err
	}

	_, err = proc.Text(r.clonePath(), "git", "worktree", "add", "-q", "--detach", path, r.st.Config.Base)

	return err //nolint:wrapcheck // the error names the command
}

// dropWorktree removes the worktree of a task, and it reports success. A
// failure of git prints a warning and does not end the command, because the
// caller has already written the result of the task.
func (r *run) dropWorktree(ref string) (bool, error) {
	path, clone := r.worktree(ref), r.clonePath()

	if !exists(clone) {
		return os.RemoveAll(path) == nil, nil
	}

	if !exists(path) {
		_, _, err := proc.Try(clone, "git", "worktree", "prune")

		return true, err //nolint:wrapcheck // the error names the command
	}

	out, ok, err := proc.Try(clone, "git", "worktree", "remove", "--force", path)
	if err != nil {
		return false, err //nolint:wrapcheck // the error names the command
	}

	if !ok && exists(path) {
		// git has no record of a directory that an earlier removal left in
		// part, so the command deletes that directory itself.
		_ = os.RemoveAll(path) //nolint:errcheck // the check of the path follows

		_, _, err = proc.Try(clone, "git", "worktree", "prune")
		if err != nil {
			return false, err //nolint:wrapcheck // the error names the command
		}
	}

	if exists(path) {
		r.warnf(
			"cannot remove the worktree %s: %s. Remove it with `git worktree remove --force %s` in %s",
			path, strings.TrimSpace(out.Stderr), proc.Quote(path), clone,
		)

		return false, nil
	}

	return true, nil
}

// dropScratch deletes each file larger than 100 KiB in the scratch
// directory of a task. The agents of later reviews read the smaller files,
// such as patches and probe tests. A failure prints a warning and does not
// end the command, because the caller has already written the result of
// the task.
func (r *run) dropScratch(ref string) error {
	scratch := filepath.Join(r.taskDir(ref), "scratch")

	// Go makes the directories of its module cache read-only, and find
	// cannot delete a file in a read-only directory.
	_, _, err := proc.Try(r.repo, "chmod", "-R", "u+rwX", scratch)
	if err != nil {
		return err //nolint:wrapcheck // the error names the command
	}

	out, ok, err := proc.Try(r.repo, "find", scratch, "-type", "f", "-size", largeFile, "-delete")
	if err != nil {
		return err //nolint:wrapcheck // the error names the command
	}

	if !ok {
		// find prints one line per file that it cannot delete.
		cause, _, _ := strings.Cut(strings.TrimSpace(out.Stderr), "\n")
		r.warnf("cannot delete the large files of the directory %s: %s", scratch, cause)
	}

	return nil
}

// endLaunch removes the worktree of a launch that an answer ended, and it
// returns the action. The agent of the launch can still run, and the step
// command refuses its task. So the action tells the caller not to run
// step, and why completes that sentence.
func (r *run) endLaunch(ref, why string) (string, error) {
	_, err := r.dropWorktree(ref)

	return fmt.Sprintf(
		" The agent of %s can still run. When it ends, do not run `%s step` for it, because %s.", ref, program, why,
	), err
}
