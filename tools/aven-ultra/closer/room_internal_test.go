package closer

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/memory"
)

// fillMemory puts the commands of the fixture into a slice with a limit of
// 10 GB, whose processes hold used GB.
func (f *fixture) fillMemory(used int) {
	f.t.Helper()

	root := filepath.Join(f.tmp, "root")
	slice := filepath.Join(root, "sys", "fs", "cgroup", "claude.slice")
	f.write("0::/claude.slice/a.scope\n", root, "proc/self/cgroup")
	f.write(fmt.Sprintln(10*gigabyte), slice, "memory.max")
	f.write("full avg10=0.00 avg60=1.00 avg300=0.00 total=0\n", slice, "memory.pressure")

	f.env["STAT"] = filepath.Join(slice, "memory.stat")
	f.setMemory(used)
}

// setMemory sets the memory that the processes of the slice hold, in GB.
// The variable STAT names the file, so a step can change it too.
func (f *fixture) setMemory(used int) {
	f.t.Helper()
	f.write(fmt.Sprintf("anon %d\nshmem 0\n", used*gigabyte), f.env["STAT"])
}

// startWaiting starts a landing whose output it returns as a file, and it
// waits until the landing printed its WAIT line.
//
// The landing writes its output to the file, as in a background Bash call,
// and the WAIT line reaches the file during the wait.
func (l *landingFixture) startWaiting() (*started, string) {
	l.t.Helper()

	l.env[memoryWaitEnv] = "1m"

	file := l.write("", l.tmp, "output")
	landing := l.command("land", ref)
	landing.Path = "/bin/sh"
	landing.Args = append([]string{"sh", "-c", `exec "$0" "$@" >"$OUTPUT"`}, landing.Args...)
	landing.Env = append(landing.Env, "OUTPUT="+file)

	s := l.startBuilt(landing)

	l.waitFor("the landing did not wait", func() bool { return strings.HasSuffix(l.read(file), "\n") })
	require.Contains(l.t, l.read(file), "WAIT ")

	return s, file
}

func TestMemoryShortage(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		used     uint64
		pressure float64
		short    bool
	}{
		"enough memory":                      {used: 6, pressure: 4.9},
		"less memory than the floor":         {used: 7, short: true},
		"commands that wait for memory":      {used: 1, pressure: 5, short: true},
		"more memory in use than the limits": {used: 11, short: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := memoryShortage(memory.Usage{
				Slice: "claude.slice", Limit: 10 * gigabyte, Used: tc.used * gigabyte, Pressure: tc.pressure,
			}, 40)
			assert.Equal(t, tc.short, got != "", got)
		})
	}
}

func TestLandingWaitsForMemory(t *testing.T) {
	t.Parallel()

	const wait = "WAIT claude.slice has 1.0 GB of memory free of 10.0 GB, and its commands waited for memory in 1% of the" +
		" last minute. A landing requires 4.0 GB of free memory, and less than 5% of the last minute. The landing waits up" +
		" to 1m00s for memory."

	// The second check stands in for another session that fills the memory
	// during the check.
	tests := map[string]struct {
		check string
		used  int

		// checked says whether the check ran before the wait.
		checked bool
	}{
		"before the check":  {check: recordRun, used: 9},
		"before the commit": {check: recordRun + `; echo "anon $FULL" >"$STAT"`, used: 1, checked: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, `touch "$HOOKED"`, "--check", tc.check)
			l.fillMemory(tc.used)

			l.env["HOOKED"] = filepath.Join(l.tmp, "hooked")
			l.env["FULL"] = fmt.Sprint(9 * gigabyte)

			landing, file := l.startWaiting()
			assert.Equal(t, wait+"\n", l.read(file))
			assert.Equal(t, tc.checked, has(l.ran))
			assert.False(t, has(l.env["HOOKED"]))
			assert.Equal(t, stateApproved, l.task(ref).State)

			// The wait before the commit leaves the main checkout alone.
			assert.Empty(t, l.git(l.repo, "status", "--porcelain"))

			l.setMemory(1)
			require.Zero(t, landing.wait().status)

			out := l.newLanded(output{stdout: l.read(file)})
			l.assertLanded(out)
			assert.Regexp(t, `^the landing waited \d+s for memory$`, out.lines[1])
			assert.True(t, has(l.env["HOOKED"]))
		})
	}
}

func TestLandingChecksBaseBranchThatMovedDuringWait(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--check", `ls >"$SEEN"`)
	l.fillMemory(9)

	l.env["SEEN"] = filepath.Join(l.tmp, "seen")

	landing, file := l.startWaiting()
	l.commitFile(l.repo, "moved.txt", "moved\n", "feat: add a file in another session")
	l.setMemory(1)

	status := landing.wait().status
	l.assertLanded(l.newLanded(output{stdout: l.read(file), status: status}))
	assert.Contains(t, strings.Fields(l.read(l.env["SEEN"])), "moved.txt")
}

func TestLandingChecksBaseBranchThatMovedDuringWaitBeforeCommit(t *testing.T) {
	t.Parallel()

	// Another command of the run can sync the work clone during the wait. The
	// base branch of the clone then does not show that the check missed the
	// commit. Without such a command, only the landing syncs the clone.
	for name, synced := range map[string]bool{
		"the work clone has the commit":   true,
		"the work clone lacks the commit": false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// Only the first run of the check fills the memory, so the landing
			// does not wait again after the second run. A third run fails, so
			// that a landing which never finds the commit ends.
			l := newLanding(
				t,
				"exit 0",
				"--check",
				`ls >"$SEEN"; echo >>"$RUNS"; test "$(wc -l <"$RUNS")" -le 2 || exit 1; `+
					`test -e "$RAN" || { sleep 2; echo "anon $FULL" >"$STAT"; }; `+recordRun,
			)
			l.fillMemory(1)

			l.env["SEEN"] = filepath.Join(l.tmp, "seen")
			l.env["RUNS"] = filepath.Join(l.tmp, "runs-of-check")
			l.env["FULL"] = fmt.Sprint(9 * gigabyte)

			landing, file := l.startWaiting()
			require.NotContains(t, strings.Fields(l.read(l.env["SEEN"])), "moved.txt")

			l.commitFile(l.repo, "moved.txt", "moved\n", "feat: add a file in another session")

			if synced {
				l.git(l.clone(), baseFetch(l.repo, "main")...)
			}

			l.setMemory(1)

			status := landing.wait().status
			l.assertLanded(l.newLanded(output{stdout: l.read(file), status: status}))
			assert.Contains(t, strings.Fields(l.read(l.env["SEEN"])), "moved.txt")

			// The times hold only the second run of the check.
			assert.Less(t, l.state().Landings[0].Times[stepCheck], 2.0)
		})
	}
}

func TestLandingStopsForTaskNotedDuringWaitBeforeCommit(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--check", recordRun+`; echo "anon $FULL" >"$STAT"`)
	l.fillMemory(1)

	l.env["FULL"] = fmt.Sprint(9 * gigabyte)

	landing, _ := l.startWaiting()
	require.True(t, has(l.ran))

	head := l.git(l.repo, "rev-parse", "HEAD")
	l.cmd("set", ref, stateNoted, "--note", "the user dropped it")
	l.setMemory(1)

	out := landing.wait()
	assert.Equal(t, 1, out.status)
	assert.Contains(t, out.stderr, ref+" is noted")
	assert.Equal(t, stateNoted, l.task(ref).State)
	assert.Equal(t, head, l.git(l.repo, "rev-parse", "HEAD"))
}

func TestLandingKeepsFileWrittenDuringWaitBeforeCommit(t *testing.T) {
	t.Parallel()

	// A failed commit resets the main checkout and deletes its untracked
	// files.
	l := newLanding(t, "exit 1", "--check", recordRun+`; echo "anon $FULL" >"$STAT"`)
	l.fillMemory(1)

	l.env["FULL"] = fmt.Sprint(9 * gigabyte)

	landing, file := l.startWaiting()
	require.True(t, has(l.ran))

	mine := l.write("mine\n", l.repo, "mine.txt")
	l.setMemory(1)

	status := landing.wait().status
	assert.Equal(t, failedStatus, status)
	assert.Equal(t, codeDirty, l.newLanded(output{stdout: l.read(file)}).result())
	require.True(t, has(mine), "the landing deleted the file")
	assert.Equal(t, "mine\n", l.read(mine))
	assert.Equal(t, stateApproved, l.task(ref).State)
}

func TestLandingOfLandedTaskDoesNotWaitForMemory(t *testing.T) {
	t.Parallel()

	// The commit hook of the first landing fills the memory, so the second
	// landing takes the lock during the shortage.
	l := newLanding(t, `echo "anon $FULL" >"$STAT"`, "--check", holdStep)
	l.fillMemory(1)

	l.env["FULL"] = fmt.Sprint(9 * gigabyte)
	l.env[memoryWaitEnv] = "50ms"

	first, second := l.landTwice()
	l.assertLanded(first)
	assert.NotZero(t, second.status)
	assert.NotContains(t, second.stdout, "WAIT")
	assert.Contains(t, second.stderr, ref+" is landed")
}

func TestLandingEndsWhenMemoryRemainsShort(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--check", recordRun)
	l.fillMemory(9)

	l.env[memoryWaitEnv] = "50ms"

	out := l.land()
	l.assertFailed(out, codeLowMemory)
	assert.Contains(t, out.lines[1], "claude.slice has 1.0 GB of memory free of 10.0 GB")
	assert.Contains(t, out.action(), "as "+l.reference("landing.md")+" says for LOWMEMORY, and land again.")
	assert.NotContains(t, out.action(), "The task has ended")
	assert.False(t, has(l.ran))
	assert.Equal(t, stateApproved, l.task(ref).State)

	assert.Contains(t, l.land().action(), "The task has ended in LOWMEMORY 2 times.")

	// A lower floor lets the task land with the same memory.
	l.cmd("config", "--memory-floor-percent", "5")

	out = l.land()
	l.assertLanded(out)
	assert.NotContains(t, out.stdout, "WAIT")
}

func TestLandingStartsWithoutMemoryFloor(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--memory-floor-percent", "0")
	l.fillMemory(10)
	l.assertLanded(l.land())
}

func TestLandingStartsWhenItCannotMeasureMemory(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0")
	l.fillMemory(9)
	l.write("many\n", l.tmp, "root/sys/fs/cgroup/claude.slice/memory.max")

	out := l.land()
	l.assertLanded(out)
	assert.Contains(t, out.lines[0], "the landing does not wait for memory, because it cannot measure the memory: ")
}

func TestRunWithoutMemoryFloorTakesDefault(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	f.dropKeys("config.memoryFloorPercent")
	assert.InDelta(t, defaultMemoryFloor, f.state().Config.MemoryFloorPercent, 0)
	assert.Equal(t, []string{"40%"}, f.status("memory floor"))
	assert.Equal(t, 30*time.Minute, memoryWait)
}
