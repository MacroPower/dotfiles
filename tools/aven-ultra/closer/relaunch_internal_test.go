package closer

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// laterFile is a file that the agent of a relaunch adds to the task.
const laterFile = "later.txt"

// holding starts a landing whose step holdStep runs, and it returns the
// landing during that step.
func (l *landingFixture) holding() *started {
	l.t.Helper()

	landing := l.start("land", ref)
	l.waitFor("the step did not start", func() bool { return has(l.ran) })

	return landing
}

// release ends the step of [landingFixture.holding].
func (l *landingFixture) release() {
	l.t.Helper()
	require.NoError(l.t, os.Remove(l.ran))
}

// assertStopped checks that a landing stopped for a relaunch. The landing
// did not print a result, and it did not change the main checkout or the
// work of the task.
func (l *landingFixture) assertStopped(out output) {
	l.t.Helper()
	assert.Equal(l.t, 1, out.status, out.stdout+out.stderr)
	assert.Empty(l.t, out.stdout)
	assert.Contains(l.t, out.stderr, "another command, such as args, started "+ref+" again during this landing")
	assert.Equal(l.t, "init", l.git(l.repo, "log", "--format=%s"))
	assert.Empty(l.t, l.git(l.repo, "status", "--porcelain"))
	assert.Equal(l.t, []string{"main", "task/" + ref}, l.branches(l.clone()))
	assert.True(l.t, has(l.wt, laterFile))
	assert.Empty(l.t, l.task(ref).Failures)
}

func TestLandingStopsForTaskRelaunchedDuringCheck(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		check string
		flags []string

		// uncommitted says that the agent did not commit its file yet.
		uncommitted bool
	}{
		"a landing that commits":            {check: holdStep},
		"a landing that proposes":           {check: holdStep, flags: []string{"--target", "pr"}},
		"a check that fails":                {check: holdStep + "; exit 1"},
		"a file that the agent still edits": {check: holdStep, uncommitted: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0", append(tc.flags, "--check", tc.check)...)
			landing := l.holding()

			assert.Contains(t, l.call("args", ref).stderr, ref+": approved to inflight")

			if tc.uncommitted {
				l.write("later\n", l.wt, laterFile)
			} else {
				l.commitFile(l.wt, laterFile, "later\n", "wip")
			}

			l.release()
			l.assertStopped(landing.wait())
			assert.Equal(t, stateInflight, l.task(ref).State)
		})
	}
}

func TestLandingStopsForTaskThatLaterLandingTakes(t *testing.T) {
	t.Parallel()

	// The new launch can end during the check, and its landing then sets the
	// task to approved again.
	l := newLanding(t, "exit 0", "--check", holdStep)
	first := l.holding()

	l.cmd("args", ref)
	l.commitFile(l.wt, laterFile, "later\n", "wip")

	second := l.start("land", ref)

	l.waitFor("the second landing did not set the task to approved", func() bool {
		return l.task(ref).State == stateApproved
	})
	l.release()
	l.assertStopped(first.wait())

	// The second landing runs the check on the change of the new launch.
	l.waitFor("the check of the second landing did not start", func() bool { return has(l.ran) })
	l.release()
	l.assertLanded(l.newLanded(second.wait()))
	assert.True(t, has(l.repo, laterFile))
}

func TestArgsRefusesTaskWhoseLandingCommits(t *testing.T) {
	t.Parallel()

	l := newLanding(t, holdStep)
	l.addOther(nil)

	landing := l.holding()
	before := l.task(ref)

	assert.Contains(t, l.refused("args", ref), "a landing commits or proposes "+ref+" now")
	assert.Equal(t, before, l.task(ref))

	// The landing holds only the lock of its own task.
	l.cmd("args", otherRef)

	l.release()
	l.assertLanded(l.newLanded(landing.wait()))
	assert.False(t, has(l.wt))
	assert.Equal(t, stateInflight, l.task(otherRef).State)

	// The landing gave the lock back.
	l.cmd("args", ref)
}

func TestSetRefusesTaskWhoseLandingCommits(t *testing.T) {
	t.Parallel()

	l := newLanding(t, holdStep)
	landing := l.holding()
	before := l.task(ref)
	edits := l.edits()

	for state, flags := range map[string][]string{
		statePending: nil,
		stateNoted:   {"--note", note},
		stateClosed:  {"--note", note},
	} {
		refusal := l.refused(append([]string{"set", ref, state}, flags...)...)
		assert.Contains(t, refusal, "a landing commits or proposes "+ref+" now")
		assert.Contains(t, refusal, "run set "+ref+" "+state+" again")
	}

	assert.Equal(t, before, l.task(ref))
	assert.Equal(t, edits, l.edits())
	assert.Empty(t, l.notes(ref))
	assert.True(t, has(l.wt))

	l.release()
	l.assertLanded(l.newLanded(landing.wait()))

	// The landing gave the lock back.
	l.set(ref, statePending)
}
