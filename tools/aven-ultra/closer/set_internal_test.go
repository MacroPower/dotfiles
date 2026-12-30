package closer

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// notedBranch returns the text that the set command adds to the note of a
// noted task for the branch that it keeps.
func (f *fixture) notedBranch(name string) string {
	f.t.Helper()

	return fmt.Sprintf(
		"\n\nIn the work clone %s of %s, the branch %s holds the work of this attempt.", f.clone(), f.repo, name,
	)
}

// bringIn brings a branch of the work clone into main in the main checkout,
// as a pull request does on the remote. how is squash for one commit, merge
// for a merge commit, rebase for a copy of each commit, or ff for a
// fast-forward.
func (f *fixture) bringIn(name, how string) {
	f.t.Helper()

	f.git(f.repo, "fetch", "-q", f.clone(), "refs/heads/"+name)

	tip := f.git(f.repo, "rev-parse", "FETCH_HEAD")

	switch how {
	case "squash":
		f.git(f.repo, "merge", "-q", "--squash", tip)
		f.git(f.repo, "commit", "-q", "--no-verify", "-m", "squash")

	case "merge":
		f.git(f.repo, "merge", "-q", "--no-verify", "--no-ff", "--no-edit", tip)
	case "rebase":
		f.git(f.repo, "cherry-pick", "main.."+tip)
	case "ff":
		f.git(f.repo, "merge", "-q", "--ff-only", tip)
	default:
		require.Fail(f.t, "unknown merge "+how)
	}
}

func TestSetChangesAvenTask(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// edit is the status that the aven task gets, or an empty text.
		edit  string
		note  string
		named bool
	}{
		stateNoted:   {edit: statusTodo, note: note, named: true},
		stateClosed:  {edit: statusDone, note: note},
		stateLanded:  {edit: statusDone},
		statePending: {},
	}
	for state, tc := range tests {
		t.Run(state, func(t *testing.T) {
			t.Parallel()

			f := newGitFixture(t)
			f.running()
			f.commit(ref)

			var notes []string

			if tc.note != "" {
				notes = []string{tc.note}
			}

			if tc.named {
				notes[0] += f.notedBranch(attemptBranch)
			}

			f.set(ref, state)
			assert.Equal(t, state, f.task(ref).State)
			assert.Equal(t, notes, f.notes(ref))

			edits := []string{ref + " active"}
			if tc.edit != "" {
				edits = append(edits, ref+" "+tc.edit)
			}

			assert.Equal(t, edits, f.edits())
		})
	}
}

func TestSetDeletesScratchDirectoryOfSettledTask(t *testing.T) {
	t.Parallel()

	for state, keeps := range map[string]bool{stateLanded: false, stateClosed: false, stateNoted: true} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()

			f := newGitFixture(t)
			f.running()

			scratch := f.addScratch()

			// The deletion of the temporary directory of the test needs a
			// writable directory.
			t.Cleanup(func() {
				_ = os.Chmod(filepath.Join(scratch, "cache"), 0o755) //nolint:errcheck // the command can delete it
			})

			f.set(ref, state)

			if keeps {
				assert.True(t, has(scratch, "cache", "go.mod"))
			} else {
				f.assertScratchDeleted(scratch)
			}
		})
	}
}

func TestSetSettlesTaskWhoseScratchDirectoryStays(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.running()

	rm := f.write("#!/bin/sh\necho 'rm: a: busy' >&2\necho b >&2\nexit 1\n", f.tmp, "bin", "rm")
	require.NoError(t, os.Chmod(rm, 0o755))

	scratch := filepath.Join(f.taskDir(ref), "scratch")
	assert.Equal(t, "cannot delete the scratch directory "+scratch+": rm: a: busy\n"+ref+" closed\n",
		f.set(ref, stateClosed))
	assert.Equal(t, stateClosed, f.task(ref).State)
}

func TestSetClosesTaskWithoutDirectory(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	f.triage(row(ref))
	require.False(t, has(f.taskDir(ref)))

	assert.Equal(t, ref+" closed\n", f.set(ref, stateClosed))
	assert.Equal(t, stateClosed, f.task(ref).State)
}

func TestSetChecksNote(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	wt := f.running().Task.Worktree
	before := f.state()

	for _, state := range states {
		if !slices.Contains([]string{stateNoted, stateClosed}, state) {
			assert.Contains(t, f.refused("set", ref, state, "--note", note),
				"--note applies only to the states noted and closed")

			continue
		}

		for _, flags := range [][]string{{}, {"--note", ""}, {"--note", "  "}} {
			refusal := f.refused(append([]string{"set", ref, state}, flags...)...)
			assert.Contains(t, refusal, "the state "+state+" takes a note")
			assert.Contains(t, refusal, "Pass --note TEXT")
		}
	}

	assert.Equal(t, before, f.state())
	assert.Equal(t, []string{ref + " active"}, f.edits())
	assert.Empty(t, f.notes(ref))
	assert.True(t, has(wt))
}

func TestSetNamesPullRequest(t *testing.T) {
	t.Parallel()

	t.Run("in the note of a noted task", func(t *testing.T) {
		t.Parallel()

		l := newProposal(t)
		l.triage(row(otherRef))
		l.cmd("opened", ref, pullURL)
		l.set(ref, stateNoted)
		assert.Equal(t, []string{
			note + l.notedBranch(prHead) + " The pull request of that branch is " + pullURL + ".",
		}, l.notes(ref))

		// A task that never started has no branch to name.
		l.set(otherRef, stateNoted)
		assert.Equal(t, []string{note}, l.notes(otherRef))
	})

	t.Run("in the output for a closed task", func(t *testing.T) {
		t.Parallel()

		l := newProposal(t)
		l.cmd("opened", ref, pullURL)
		assert.Equal(t, ref+" closed\n"+ref+" records the pull request "+pullURL+
			", which the command did not close\n", l.set(ref, stateClosed))
	})
}

func TestSetChangesNothingWhenAvenFails(t *testing.T) {
	t.Parallel()

	for _, command := range []string{"edit", "note"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			wt := f.running().Task.Worktree
			before := f.state()

			f.fail(command)
			assert.Contains(t, f.refused("set", ref, stateNoted, "--note", note), "aven "+command+" "+ref)
			assert.Equal(t, before, f.state())
			assert.Empty(t, f.notes(ref))
			assert.True(t, has(wt))

			f.pass(command)
			f.set(ref, stateNoted)
			assert.Len(t, f.notes(ref), 1)
			assert.Equal(t, statusTodo, f.db().Tasks[ref].Status)
		})
	}
}

func TestSetLandedRemovesWorkThatBaseBranchHolds(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// want holds the lines before the last one. WT stands for the
		// worktree.
		want   []string
		merged bool
		dirty  bool
		branch bool
	}{
		"the base branch holds the change": {merged: true},
		"the base branch lacks the change": {
			want: []string{"kept the branch " + attemptBranch + ", whose change main lacks"}, branch: true,
		},
		"a worktree with a file that git does not track": {
			merged: true, dirty: true, want: []string{"kept dirty worktree WT"}, branch: true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0")

			if tc.merged {
				l.bringIn(attemptBranch, "squash")
			}

			if tc.dirty {
				l.write("probe\n", l.wt, "probe.txt")
			}

			want := strings.Join(append(tc.want, ref+" landed"), "\n") + "\n"
			assert.Equal(t, strings.ReplaceAll(want, "WT", l.wt), l.set(ref, stateLanded))
			assert.Equal(t, tc.dirty, has(l.wt))
			assert.Equal(t, tc.branch, slices.Contains(l.branches(l.clone()), attemptBranch))
			assert.Equal(t, []string{ref + " active", ref + " done"}, l.edits())
			assert.Equal(t, stateLanded, l.task(ref).State)
		})
	}
}

func TestSetLandedKeepsBranchThatGitCannotDelete(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0")
	l.bringIn(attemptBranch, "squash")

	// git deletes no branch that a worktree has checked out.
	other := filepath.Join(l.tmp, "other")
	l.git(l.clone(), "worktree", "remove", "--force", l.wt)
	l.git(l.clone(), "worktree", "add", "-q", other, attemptBranch)

	lines := strings.Split(l.set(ref, stateLanded), "\n")
	require.Len(t, lines, 3)
	assert.True(
		t,
		strings.HasPrefix(lines[0], "kept the branch "+attemptBranch+", which git cannot delete: "),
		lines[0],
	)
	assert.Contains(t, lines[0], other)
	assert.Equal(t, ref+" landed", lines[1])
	assert.Contains(t, l.branches(l.clone()), attemptBranch)
	assert.Equal(t, []string{ref + " active", ref + " done"}, l.edits())
	assert.Equal(t, stateLanded, l.task(ref).State)
}

func TestSetNotedPrintsTaskThatWaitsForIt(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	f.triage(row(ref), map[string]any{"ref": otherRef, "after": []string{ref}})

	stuck := "stuck " + otherRef + " waits for noted " + ref + " | t"
	assert.Equal(t, ref+" noted\n"+stuck+"\n", f.set(ref, stateNoted))
	assert.Contains(t, strings.Split(f.cmd("status"), "\n"), stuck)
	assert.Equal(t, otherRef+" noted\n", f.set(otherRef, stateNoted))
}

func TestSetNotedOmitsCycle(t *testing.T) {
	t.Parallel()

	const unrelated = "APP-0001"

	f := newFixture(t)
	f.init()
	f.triage(row(ref), row(otherRef), row(unrelated))
	f.edit(func(st *state) {
		st.Tasks[ref].After = []string{otherRef}
		st.Tasks[otherRef].After = []string{ref}
	})

	// The caller notes each task that the command names, and it can repair
	// the cycle instead.
	assert.Equal(t, unrelated+" noted\n", f.set(unrelated, stateNoted))
	assert.Contains(t, f.cmd("status"), "\nstuck "+ref+" waits for "+otherRef+", which waits for "+ref+" | t\n")
}
