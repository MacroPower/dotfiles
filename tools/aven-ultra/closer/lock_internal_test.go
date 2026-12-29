package closer

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// lockIndex is a script for [fixture.wrapGit]. When the arguments of a
	// git command open with the text of LOCK_AT, it creates the lock file of
	// the index of the checkout for the time of the command, so git fails.
	// It does so for the first LOCK_TIMES such commands, and it adds one line
	// per such command to the file that LOCKED names.
	lockIndex = `case "$*" in
"$LOCK_AT"*)
  echo x >>"$LOCKED"
  if test "$(wc -l <"$LOCKED")" -le "$LOCK_TIMES"; then
    lock=$("$REAL_GIT" rev-parse --path-format=absolute --git-path index.lock)
    touch "$lock"
    "$REAL_GIT" "$@"
    status=$?
    rm -f "$lock"
    exit $status
  fi
  ;;
esac`

	// notRestored is the line above the error of a git command that did not
	// restore the main checkout.
	notRestored = "the landing did not restore the main checkout, which still holds the changes of task/" + ref + ":"

	// noLanding, needsNext, and needsArgs are what the land command says
	// about a task that it refuses. Each refusal holds one of them.
	noLanding = "does not need a landing or a relaunch"
	needsNext = "next command"
	needsArgs = "args command"
)

// lockedCommand is a git command of a landing that takes the lock file of
// an index.
type lockedCommand struct {
	// at opens the arguments of the command.
	at   string
	hook string

	// want is the result of the landing after the test removes the lock.
	want string

	// worktree says that the command runs in the worktree of the task. It
	// runs only when the base branch moved.
	worktree bool

	// restores says that the command restores the main checkout, which
	// otherwise keeps the changes of the task.
	restores bool
}

var lockedCommands = map[string]lockedCommand{
	"the merge into the worktree":       {at: "merge --no-verify", hook: "exit 0", want: codeOK, worktree: true},
	"the squash":                        {at: "merge --squash", hook: "exit 0", want: codeOK},
	"the write-tree":                    {at: "write-tree", hook: "exit 0", want: codeOK},
	"the commit":                        {at: "commit -F", hook: "exit 0", want: codeOK},
	"the restore after a failed commit": {at: "reset -q --hard", hook: "exit 1", want: codeCommitFail, restores: true},
}

// wrapGit puts a shell script before git on the PATH of the commands. The
// script runs body first, and then the git that REAL_GIT names.
func (f *fixture) wrapGit(body string) {
	f.t.Helper()

	dir := filepath.Join(f.tmp, "wrapper")
	file := f.write("#!/bin/sh\n"+body+"\nexec \"$REAL_GIT\" \"$@\"\n", dir, "git")
	require.NoError(f.t, os.Chmod(file, 0o755))

	f.env["REAL_GIT"] = gitPath
	f.env["PATH"] = strings.Join([]string{dir, filepath.Join(f.tmp, "bin"), systemPath}, string(os.PathListSeparator))
}

// lockedLanding returns a task whose landing finds a lock file at the first
// runs of a git command.
func lockedLanding(t *testing.T, tc lockedCommand, times int) *landingFixture {
	t.Helper()

	l := newLanding(t, tc.hook)
	if tc.worktree {
		l.git(l.repo, "commit", "-q", "--no-verify", "--allow-empty", "-m", "moved")
	}

	l.env["LOCK_AT"], l.env["LOCK_TIMES"] = tc.at, strconv.Itoa(times)
	l.env["LOCKED"] = filepath.Join(l.tmp, "locked")
	l.wrapGit(lockIndex)

	return l
}

func TestLandingRunsGitAgainWhileLockFileExists(t *testing.T) {
	t.Parallel()

	for name, tc := range lockedCommands {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := lockedLanding(t, tc, 2)
			l.env[lockWaitEnv] = "1m"

			// The command fails on the lock file two times and then passes.
			out := l.land()
			assert.Equal(t, "x\nx\nx\n", l.read(l.env["LOCKED"]), out.stdout)

			if tc.want == codeOK {
				l.assertLanded(out)
				assert.Empty(t, l.git(l.repo, "status", "--porcelain"))
			} else {
				l.assertFailed(out, tc.want)
			}
		})
	}
}

func TestLandingStopsAtLockFileThatStays(t *testing.T) {
	t.Parallel()

	for name, tc := range lockedCommands {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := lockedLanding(t, tc, 1000)
			l.env[lockWaitEnv] = "1ms"
			head := l.git(l.repo, "rev-parse", "main")

			lock := filepath.Join(l.repo, ".git", "index.lock")
			if tc.worktree {
				lock = filepath.Join(l.clone(), "worktrees", "t-"+ref, "index.lock")
			}

			out := l.land()
			require.Equal(t, failedStatus, out.status, out.stdout+out.stderr)
			assert.Equal(t, codeLocked, out.result())
			assert.Equal(t, len(out.lines)-1, out.at())
			assert.NotContains(t, out.stdout, codeConflict)
			assert.Equal(t, head, l.git(l.repo, "rev-parse", "main"))
			assert.Equal(t, stateApproved, l.task(ref).State)

			action := out.action()
			assert.True(
				t,
				strings.HasPrefix(action, "Another git process held the lock file "+lock+" for more than 0s, so"+
					" the landing stopped. The lock file does not show that the task must change, so do not sync the task."),
				action,
			)
			assert.True(t, strings.HasSuffix(action, " Then land again."), action)

			restore := "The landing did not restore the main checkout " + l.repo + ", so repair it before the next landing."
			changes := l.git(l.repo, "status", "--porcelain")

			if tc.restores {
				assert.Contains(t, action, restore)
				assert.Contains(t, out.lines, notRestored)
				assert.NotEmpty(t, changes)

				return
			}

			assert.NotContains(t, action, restore)
			assert.Empty(t, changes)

			l.env["LOCK_TIMES"] = "0"
			l.assertLanded(l.land())
		})
	}
}

func TestLandingRunsFailedHookOnce(t *testing.T) {
	t.Parallel()

	// git commit takes the lock file before it runs a hook. So a lock file
	// that the output of a hook names is not the lock file of the commit.
	l := newLanding(t, `echo "fatal: Unable to create '/x/.git/index.lock': File exists."; echo ran >>"$RAN"; exit 1`)
	l.assertFailed(l.land(), codeCommitFail)
	assert.Equal(t, "ran\n", l.read(l.ran))
}

func TestLandingLeavesEmptyDirectoryThatGitCannotRemove(t *testing.T) {
	t.Parallel()

	// The sandbox of a session protects an empty directory of the main
	// checkout. git clean fails on it, and git status does not list it.
	l := newLanding(t, "exit 1")
	kept := filepath.Join(l.repo, "kept")
	require.NoError(t, os.MkdirAll(filepath.Join(kept, "empty"), 0o755))
	l.refuseWrites(kept)

	l.assertFailed(l.land(), codeCommitFail)
	assert.True(t, has(kept, "empty"))
	assert.Empty(t, l.git(l.repo, "for-each-ref", "refs/ultraclose"))
}

func TestHeldLock(t *testing.T) {
	t.Parallel()

	const locked = "fatal: Unable to create '/r/.git/index.lock': File exists.\n\n" +
		"Another git process seems to be running in this repository"

	tests := map[string]struct {
		text string
		want string
	}{
		"the error of git":             {text: locked, want: "/r/.git/index.lock"},
		"an error after other output":  {text: "hook output\n" + locked, want: "/r/.git/index.lock"},
		"another error":                {text: "error: Merge conflict in a.txt"},
		"the lock file of another ref": {text: "fatal: Unable to create '/r/.git/HEAD.lock': File exists."},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, heldLock(tc.text))
		})
	}

	assert.Equal(t, 10*time.Second, lockWait)
}

// refuse runs a land command that must refuse its task and change nothing.
// It returns the error, which names only the wanted step.
func (f *fixture) refuse(step string, args ...string) string {
	f.t.Helper()

	before := f.state()
	out := f.exec(append([]string{"land"}, args...)...)
	require.Equal(f.t, 1, out.status, out.stderr)
	assert.Empty(f.t, out.stdout)
	assert.Equal(f.t, before, f.state())

	for _, other := range []string{noLanding, needsNext, needsArgs} {
		assert.Equal(f.t, other == step, strings.Contains(out.stderr, other), out.stderr)
	}

	return out.stderr
}

func TestLandRefusesLandedTask(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0")
	l.assertLanded(l.land())

	head := l.git(l.repo, "rev-parse", "HEAD")

	message := l.refuse(noLanding, ref)
	assert.Contains(t, message, ref+" is landed")
	assert.Contains(t, message, "only an inflight task or an approved task")
	assert.Equal(t, head, l.git(l.repo, "rev-parse", "HEAD"))
	assert.Empty(t, l.git(l.repo, "status", "--porcelain"))
	assert.Equal(t, []string{endedText}, l.status("ended"))
}

func TestQueuedLandingRefusesTaskThatLanded(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--check", holdStep)
	first, second := l.landTwice()
	l.assertLanded(first)

	// The queued command does not print a RESULT line, and it does not run next.
	assert.Equal(t, 1, second.status)
	assert.Empty(t, second.stdout)
	assert.Contains(t, second.stderr, ref+" is landed")
	assert.Contains(t, second.stderr, noLanding)
	assert.Equal(t, subject+"\ninit", l.git(l.repo, "log", "--format=%s"))
	assert.Empty(t, l.git(l.repo, "status", "--porcelain"))
	assert.Equal(t, []string{endedText}, l.status("ended"))
}

func TestQueuedLandingKeepsConfig(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--check", `echo first >>"$RAN"`, "--health", "exit 0")
	unlock := l.holdLandings()

	defer unlock()

	landing := l.start("land", ref)

	l.waitFor("the landing did not set the task to approved", func() bool {
		return l.task(ref).State == stateApproved
	})
	l.cmd("config", "--check", `echo second >>"$RAN"; exit 1`, "--health", "exit 1")
	unlock()

	// A change of the config applies to the commands that start after it.
	l.assertLanded(l.newLanded(landing.wait()))
	assert.Equal(t, "first\n", l.read(l.ran))
}

func TestLandRefusesTaskWithoutChangeToLand(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		ref   string
		state string
		want  string

		// starts holds the tasks that the next command starts later.
		starts []string

		// kept says that the worktree of the task still exists.
		kept bool
	}{
		"a pending task": {ref: otherRef, state: statePending, want: needsNext, starts: []string{}},
		"a noted task":   {ref: ref, state: stateNoted, want: needsArgs, starts: []string{}},
		"a noted task that keeps its worktree": {
			ref: ref, state: stateNoted, want: needsArgs, starts: []string{}, kept: true,
		},
		"a closed task": {ref: ref, state: stateClosed, want: noLanding, starts: []string{otherRef}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.running()
			f.triage(row(ref), map[string]any{"ref": otherRef, "after": []string{ref}})

			if tc.ref == ref {
				f.set(ref, tc.state)
			}

			if tc.kept {
				f.write("probe\n", f.worktree(ref), "probe.txt")
			}

			assert.Contains(t, f.refuse(tc.want, tc.ref, "--next"), tc.ref+" is "+tc.state)
			assert.Equal(t, tc.starts, f.next())
		})
	}
}
