package closer

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// attemptBranch is the branch on which the task ref starts.
	attemptBranch = "task/" + ref

	// referenceBranch is a name that a person gives that branch.
	referenceBranch = "kept/" + ref

	// workFile is an uncommitted file of a worktree.
	workFile = "work.txt"

	// ownWorkOnly is what a refusal says about the work of an earlier run.
	ownWorkOnly = "a run resumes only its own work"

	// noLeftover is the last line of the leftover command.
	noLeftover = ref + " has no leftover work. A new attempt starts on a new branch from main"
)

// replaceRun starts a run in another directory of the test, and it returns
// the fixture of that run with the output of init.
func (f *fixture) replaceRun(dir string, flags ...string) (*fixture, string) {
	f.t.Helper()

	other := *f
	other.run = filepath.Join(f.tmp, dir)

	return &other, other.init(flags...)
}

// lead returns the commits of a branch of the work clone that main lacks.
func (f *fixture) lead(branch string) []string {
	f.t.Helper()

	return strings.Fields(f.git(f.clone(), "rev-list", "main.."+branch))
}

// keptBranches returns the branches that the leftover command named.
func (f *fixture) keptBranches() []string {
	f.t.Helper()

	return slices.DeleteFunc(f.branches(f.clone()), func(name string) bool {
		return !strings.HasPrefix(name, referenceBranch+"-")
	})
}

// renamedLine returns what the leftover command prints for a branch that it
// renames. commits is a count with its noun.
func renamedLine(name, kept, commits string) string {
	return fmt.Sprintf(
		"renamed the branch %s to %s, which keeps its %s as a reference, and added a note to the aven task",
		name, kept, commits,
	)
}

// keptNote returns the note of the aven task about such a branch.
func (f *fixture) keptNote(name, kept string) string {
	f.t.Helper()

	return fmt.Sprintf(
		"The branch %s of the clone %s holds an earlier attempt at this task. It had the name %s before. The branch"+
			" stays as a reference only, so do not merge it and do not rebase onto it. A new attempt starts on a new"+
			" branch from main.",
		kept, f.clone(), name,
	)
}

// These functions end the first run of a test. wt is the worktree of its
// task.

// endNoted notes the task, which removes a clean worktree.
func endNoted(f *fixture, _ string) { f.set(ref, stateNoted) }

func endNotedDirty(f *fixture, wt string) {
	f.write("work\n", wt, workFile)
	endNoted(f, wt)
}

// endLost loses the directory of the run while the task runs.
func endLost(f *fixture, _ string) { require.NoError(f.t, os.RemoveAll(f.run)) }

func endLostDirty(f *fixture, wt string) {
	f.write("work\n", wt, workFile)
	endLost(f, wt)
}

func endLostRenamed(f *fixture, wt string) {
	endLost(f, wt)
	f.git(f.clone(), "branch", "-m", attemptBranch, referenceBranch)
}

// afterRun starts a second run after a first run started the task ref, and
// it returns the worktree of that task too. commits is the
// count of the commits of the task branch, and end ends the first run. The
// second run holds the rows, or only the task ref without rows.
func (f *fixture) afterRun(commits int, end func(*fixture, string), rows ...map[string]any) (*fixture, string) {
	f.t.Helper()

	wt := f.running().Task.Worktree
	for range commits {
		f.commit(ref)
	}

	end(f, wt)

	second, _ := f.replaceRun("second")

	if len(rows) == 0 {
		rows = append(rows, row(ref))
	}

	second.triage(rows...)

	return second, wt
}

func TestRunRefusesWorkOfEarlierRun(t *testing.T) {
	t.Parallel()

	// WT stands for the worktree, and NEW for the name that the leftover
	// command gives the branch.
	const (
		committed = "committed the uncommitted changes of the worktree WT"
		removed   = "removed the worktree WT"
		branch    = "the branch " + attemptBranch
	)

	tests := map[string]struct {
		end func(*fixture, string)

		// left is what the refusal says about the task.
		left string

		// want holds the lines of the leftover command.
		want    []string
		commits int

		// kept is how many commits the renamed branch holds. The command
		// renames no branch when it is 0.
		kept int
	}{
		"the branch of a noted task": {
			commits: 1, end: endNoted, left: branch + ", 1 commit ahead of main",
			want: []string{renamedLine(attemptBranch, "NEW", "1 commit")}, kept: 1,
		},
		"a branch without a commit": {
			end: endNoted, left: branch + ", 0 commits ahead of main",
			want: []string{"deleted the branch " + attemptBranch + ", which held no commit that main lacks"},
		},
		"the dirty worktree of a noted task": {
			commits: 1, end: endNotedDirty, left: branch + ", 1 commit ahead of main, and the worktree WT",
			want: []string{committed, removed, renamedLine(attemptBranch, "NEW", "2 commits")}, kept: 2,
		},
		// The commit of the uncommitted changes gives the branch a commit,
		// so the command renames the branch.
		"the dirty worktree of a lost task without a commit": {
			end: endLostDirty, left: branch + ", 0 commits ahead of main, and the worktree WT",
			want: []string{committed, removed, renamedLine(attemptBranch, "NEW", "1 commit")}, kept: 1,
		},
		"the branch and the worktree of a lost run": {
			commits: 2, end: endLost, left: branch + ", 2 commits ahead of main, and the worktree WT",
			want: []string{removed, renamedLine(attemptBranch, "NEW", "2 commits")}, kept: 2,
		},
		"the worktree of a branch with another name": {
			commits: 2, end: endLostRenamed, left: "the worktree WT", want: []string{removed},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, wt := newGitFixture(t).afterRun(tc.commits, tc.end)
			before, notes := f.state(), f.notes(ref)

			// A refused command does not record a start of the task, so each
			// later command refuses the task again.
			for _, args := range [][]string{{"next"}, {"args", ref}, {"next"}} {
				retry := strings.Join(args, " ")
				if len(args) > 1 {
					retry += " again"
				}

				refusal := f.refused(args...)
				assert.Contains(t, strings.Split(refusal, "\n"), ref+": "+strings.ReplaceAll(tc.left, "WT", wt))
				assert.Contains(t, refusal, ownWorkOnly)
				assert.Contains(t, refusal, "aven-ultra close leftover <ref>")
				assert.Contains(t, refusal, "Then run aven-ultra close "+retry)
				assert.NotContains(t, refusal, "pull request")
			}

			assert.Equal(t, before, f.state())

			out := f.cmd("leftover", ref)
			kept := strings.Join(f.keptBranches(), " ")
			want := strings.Join(append(tc.want, noLeftover), "\n") + "\n"
			assert.Equal(t, strings.NewReplacer("WT", wt, "NEW", kept).Replace(want), out)
			assert.Equal(t, before, f.state())
			assert.False(t, has(wt))

			if tc.kept == 0 {
				assert.Empty(t, kept)
				assert.Equal(t, notes, f.notes(ref))
			} else {
				assert.Regexp(t, `^kept/`+ref+`-\d{8}$`, kept)
				assert.Equal(t, append(notes, f.keptNote(attemptBranch, kept)), f.notes(ref))
				assert.Len(t, f.lead(kept), tc.kept)
			}

			if slices.Contains(tc.want, committed) {
				assert.Equal(t, "work", f.git(f.clone(), "show", kept+":"+workFile))
			}

			if strings.HasPrefix(tc.left, "the worktree") {
				assert.Len(t, f.lead(referenceBranch), tc.commits)
			}

			assert.Equal(t, []string{ref}, f.next())
			assert.Empty(t, f.lead(attemptBranch))
			assert.Equal(t, attemptBranch, f.git(wt, "branch", "--show-current"))
		})
	}
}

func TestLeftoverKeepsWorkWhenAvenFails(t *testing.T) {
	t.Parallel()

	f, _ := newGitFixture(t).afterRun(1, endNoted)
	before, notes := f.state(), f.notes(ref)

	f.fail("note")
	assert.Contains(t, f.refused("leftover", ref), "aven note "+ref+" --stdin failed")
	assert.Len(t, f.lead(attemptBranch), 1)
	assert.Empty(t, f.keptBranches())
	assert.Equal(t, before, f.state())

	f.pass("note")
	f.cmd("leftover", ref)

	kept := f.keptBranches()
	require.Len(t, kept, 1)
	assert.Equal(t, append(notes, f.keptNote(attemptBranch, kept[0])), f.notes(ref))
}

func TestLeftoverNamesFreeBranch(t *testing.T) {
	t.Parallel()

	f, _ := newGitFixture(t).afterRun(1, endNoted)

	// The day can end before the command runs, so the name of the next day
	// has a branch too.
	today := time.Now()
	for _, day := range []time.Time{today, today.AddDate(0, 0, 1)} {
		f.git(f.clone(), "branch", referenceBranch+"-"+day.Format("20060102"), "main")
	}

	out := f.cmd("leftover", ref)
	kept := slices.DeleteFunc(f.keptBranches(), func(name string) bool { return len(f.lead(name)) == 0 })
	require.Len(t, kept, 1)
	assert.Regexp(t, `^kept/`+ref+`-\d{8}-2$`, kept[0])
	assert.Contains(t, out, renamedLine(attemptBranch, kept[0], "1 commit"))
	assert.Len(t, f.keptBranches(), 3)
}

func TestLeftoverKeepsCommitsOfDetachedHead(t *testing.T) {
	t.Parallel()

	f, wt := newGitFixture(t).afterRun(1, endLost)
	f.git(wt, "switch", "-q", "--detach")
	f.git(wt, "commit", "-q", "--allow-empty", "-m", "detached")

	tip := f.git(wt, "rev-parse", "HEAD")

	out := strings.Split(f.cmd("leftover", ref), "\n")
	kept := f.keptBranches()
	require.Len(t, kept, 2)
	assert.Equal(t, tip, f.git(f.clone(), "rev-parse", kept[0]))
	assert.Len(t, f.lead(kept[1]), 1)
	assert.Contains(t, out, "created the branch "+kept[0]+", which keeps the commits of the detached HEAD of the"+
		" worktree, and added a note to the aven task")
	assert.Contains(t, out, "removed the worktree "+wt)
	assert.Contains(t, out, renamedLine(attemptBranch, kept[1], "1 commit"))

	notes := f.notes(ref)
	require.Len(t, notes, 2)
	assert.Contains(t, notes[0], "The branch "+kept[0]+" of the clone "+f.clone()+" holds an earlier attempt")
	assert.Contains(t, notes[0], "the detached HEAD of the worktree")
}

func TestLeftoverTakesOnlyWorkOfEarlierRun(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	wt := f.running().Task.Worktree
	before := f.state()

	refusal := f.refused("leftover", ref)
	assert.Contains(t, refusal, ref+" has no branch and no worktree of an earlier run")
	assert.Contains(t, refusal, "the command changed nothing")
	assert.Contains(t, f.refused("leftover", otherRef), "unknown task "+otherRef)
	assert.Equal(t, before, f.state())
	assert.True(t, has(wt))
}

func TestLeftoverTakesStateOnlyForPullRequestBranch(t *testing.T) {
	t.Parallel()

	f, _ := newFixture(t).afterRun(1, endNoted)
	before := f.state()

	assert.Contains(t, f.refused("leftover", ref, "--pr", prClosed), "has no branch that a landing proposed")
	assert.Equal(t, before, f.state())
	assert.Contains(t, f.refused("next"), attemptBranch+", 1 commit ahead of main")
}

func TestLeftoverLeavesDirectoryThatIsNoWorktree(t *testing.T) {
	t.Parallel()

	f, wt := newGitFixture(t).afterRun(1, endNoted)
	f.write("f\n", wt, "file.txt")

	assert.Contains(t, f.refused("leftover", ref), wt+" is not a git worktree")
	assert.True(t, has(wt, "file.txt"))
	assert.Len(t, f.lead(attemptBranch), 1)
	assert.Equal(t, "init", f.git(f.repo, "log", "--format=%s", "main"))
}

func TestNextReportsLeftoverWorkOfWaitingTask(t *testing.T) {
	t.Parallel()

	f, _ := newFixture(t).afterRun(
		1, endNoted, row(otherRef), map[string]any{"ref": ref, "after": []string{otherRef}},
	)
	before := f.state()

	assert.Equal(t, []string{"the branch " + attemptBranch + ", 1 commit ahead of main"},
		prefixed(f.refused("next"), ref+": "))
	assert.Equal(t, before, f.state())
	assert.False(t, has(f.worktree(otherRef)))

	// Only a pending task starts, so next ignores the leftover work of a
	// task in another state.
	f.set(ref, stateNoted)
	assert.Equal(t, []string{otherRef}, f.next())
}

func TestArgsChecksLeftoverWorkOfItsTask(t *testing.T) {
	t.Parallel()

	f, _ := newFixture(t).afterRun(1, endNoted, row(otherRef), row(ref))

	assert.Equal(t, otherRef, f.one(f.cmd("args", otherRef)).Task.Ref)
	assert.Contains(t, f.refused("args", ref), ownWorkOnly)
}

func TestRunResumesItsOwnWork(t *testing.T) {
	t.Parallel()

	tests := map[string][][]string{
		"next after a noted task returns to pending": {
			{"set", ref, stateNoted, "--note", note}, {"set", ref, statePending}, {"next"},
		},
		"args of a noted task":   {{"set", ref, stateNoted, "--note", note}, {"args", ref}},
		"args of a running task": {{"args", ref}},
	}
	for name, commands := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newGitFixture(t)
			wt := f.running().Task.Worktree
			f.commit(ref)

			for _, args := range commands {
				f.cmd(args...)
			}

			assert.Len(t, f.lead(attemptBranch), 1)
			assert.Equal(t, attemptBranch, f.git(wt, "branch", "--show-current"))
			assert.Equal(t, stateInflight, f.task(ref).State)
		})
	}
}

func TestNextResumesTaskAfterFailedStart(t *testing.T) {
	t.Parallel()

	t.Run("aven fails after the worktree exists", func(t *testing.T) {
		t.Parallel()

		f := newFixture(t)
		f.init()
		f.triage(row(ref))
		f.fail("edit")
		assert.Contains(t, f.refused("next"), "aven edit")
		assert.Equal(t, statePending, f.task(ref).State)
		assert.True(t, has(f.worktree(ref)))

		f.pass("edit")
		assert.Equal(t, []string{ref}, f.next())
	})

	// git worktree add creates the branch before it creates the directory
	// of the worktree.
	t.Run("git fails after the branch exists", func(t *testing.T) {
		t.Parallel()

		f := newGitFixture(t)
		f.init()
		f.triage(row(ref))

		// The set command creates the work clone.
		f.set(ref, statePending)

		restore := f.refuseWrites(f.workOf("repo"))
		assert.Contains(t, f.refused("next"), "git worktree add")
		assert.Contains(t, f.branches(f.clone()), attemptBranch)

		restore()
		assert.Equal(t, []string{ref}, f.next())
		assert.Equal(t, attemptBranch, f.git(f.worktree(ref), "branch", "--show-current"))
	})
}

func TestSetKeepsWorkOfEarlierRun(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		end      func(*fixture, string)
		state    string
		worktree bool
	}{
		"noted, and the worktree of a lost run":  {end: endLost, state: stateNoted, worktree: true},
		"closed, and the worktree of a lost run": {end: endLost, state: stateClosed, worktree: true},
		"closed, and the branch of a noted task": {end: endNoted, state: stateClosed},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, wt := newGitFixture(t).afterRun(2, tc.end)

			want := ref + " " + tc.state + "\n"
			if tc.worktree {
				want = "kept worktree " + wt + ", which this run did not create\n" + want
			}

			assert.Equal(t, want, f.set(ref, tc.state))
			assert.Equal(t, tc.state, f.task(ref).State)
			assert.Equal(t, tc.worktree, has(wt))
			assert.Len(t, f.lead(attemptBranch), 2)

			if tc.worktree {
				assert.Equal(t, attemptBranch, f.git(wt, "branch", "--show-current"))
			}

			// The command does not record the work as the work of the run.
			f.set(ref, statePending)
			assert.Contains(t, f.refused("next"), ownWorkOnly)
		})
	}
}

func TestSetRemovesWorkOfItsRun(t *testing.T) {
	t.Parallel()

	noted, closed := []string{"set", ref, stateNoted, "--note", note}, []string{"set", ref, stateClosed, "--note", note}

	tests := map[string]struct {
		state    string
		commands [][]string
		branch   bool
	}{
		"a noted task":  {commands: [][]string{noted}, state: stateNoted, branch: true},
		"a closed task": {commands: [][]string{closed}, state: stateClosed},
		// The command deletes the branch only together with the worktree.
		"a noted task that the run closes": {
			commands: [][]string{noted, closed}, state: stateClosed, branch: true,
		},
		"a noted task that the run starts again and closes": {
			commands: [][]string{noted, {"args", ref}, closed}, state: stateClosed,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newGitFixture(t)
			wt := f.running().Task.Worktree
			f.commit(ref)

			out := ""
			for _, args := range tc.commands {
				out = f.cmd(args...)
			}

			assert.Equal(t, ref+" "+tc.state+"\n", out)
			assert.False(t, has(wt))
			assert.Equal(t, tc.branch, slices.Contains(f.branches(f.clone()), attemptBranch))
		})
	}
}

func TestSetKeepsDirtyWorktreeOfItsRun(t *testing.T) {
	t.Parallel()

	for _, state := range []string{stateNoted, stateClosed} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()

			f := newGitFixture(t)
			wt := f.running().Task.Worktree
			f.commit(ref)
			f.write("work\n", wt, workFile)

			assert.Equal(t, "kept dirty worktree "+wt+"\n"+ref+" "+state+"\n", f.set(ref, state))
			assert.True(t, has(wt, workFile))
			assert.Len(t, f.lead(attemptBranch), 1)
		})
	}
}

func TestRunAfterLostStateFile(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// dir is the directory of the --run flag, and want is the directory
		// that the run takes.
		dir     string
		want    string
		flags   []string
		started bool
		resumes bool
	}{
		"a new directory":                     {dir: "second", want: "second", started: true},
		"the directory of a started task":     {dir: "run", want: "run-2", started: true},
		"the directory of a run without work": {dir: "run", want: "run-2", resumes: true},
		"the directory of a started task with --force": {
			dir: "run", flags: []string{"--force"}, want: "run", started: true, resumes: true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.init()
			f.triage(row(ref))

			if tc.started {
				f.next()
				f.commit(ref)
			}

			require.NoError(t, os.Remove(filepath.Join(f.run, stateFile)))

			second, out := f.replaceRun(tc.dir, tc.flags...)
			second.run = filepath.Join(f.tmp, tc.want)
			assert.Contains(t, out, "run="+second.run+" ")
			assert.Equal(t, tc.want == "run", has(f.run, stateFile))
			assert.Empty(t, second.state().Tasks)

			second.triage(row(ref))

			if !tc.resumes {
				assert.Contains(t, second.refused("next"), ownWorkOnly)

				return
			}

			assert.Equal(t, []string{ref}, second.next())

			if tc.started {
				// The relaunch resumes at a review round, because the branch
				// still holds its commit.
				assert.NotNil(t, second.one(second.cmd("args", ref)).Task.Resume)
			}
		})
	}
}
