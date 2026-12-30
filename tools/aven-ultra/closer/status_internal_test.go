package closer

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// endedLine is the line of status for a run that has ended, and
	// watchEnded is that of watch.
	endedLine  = "ended: " + endedText
	watchEnded = "ENDED " + endedText
)

// setTasks gives the run one task per ref without a command per task.
func (f *fixture) setTasks(states map[string]string) {
	f.t.Helper()
	f.edit(func(st *state) {
		st.Tasks = map[string]*task{}
		for ref, state := range states {
			st.Tasks[ref] = &task{Title: "t", State: state, Priority: noneSet}
		}
	})
}

// exit waits for the end of a command that must pass, and it returns the
// lines of its stdout.
func (f *fixture) exit(ended <-chan output) []string {
	f.t.Helper()

	select {
	case out := <-ended:
		require.Zero(f.t, out.status, out.stderr)

		return strings.Split(strings.TrimSuffix(out.stdout, "\n"), "\n")

	case <-time.After(time.Minute):
		require.Fail(f.t, "the command does not end")

		return nil
	}
}

// watchUntil starts a watch command, which must keep running until another
// command changes the run. It returns the lines that watch printed.
func (f *fixture) watchUntil(args ...string) []string {
	f.t.Helper()

	watch := f.start("watch", "--interval", "0.05")
	ended := make(chan output, 1)

	go func() { ended <- watch.wait() }()

	// This command measures the disks as well, so a watch command that
	// does not wait has the time to end first.
	f.cmd("status")

	select {
	case out := <-ended:
		require.Fail(f.t, "watch ended early", "%s%s", out.stdout, out.stderr)
	default:
	}

	f.cmd(args...)

	return f.exit(ended)
}

func TestStatusGivesNextAction(t *testing.T) {
	t.Parallel()

	// The test replaces REFERENCES with the directory of the skill.
	const (
		setup  = "REFERENCES/setup.md"
		report = "REFERENCES/report.md"
		resume = "REFERENCES/" + resumeSteps
	)

	tests := map[string]struct {
		state   string
		session string
		want    string
		without string
	}{
		"a run without a task": {want: "Finish the setup", without: report},
		"a pending task":       {state: statePending, want: "Run aven-ultra close next", without: setup},
		"an inflight task":     {state: stateInflight, want: "End the turn", without: "next"},
		"an approved task": {
			state: stateApproved, want: "aven-ultra close land <ref> --next", without: "Run aven-ultra close next",
		},
		"the run of another session": {
			state: stateInflight, session: "second", want: resume, without: "End the turn",
		},
		"a run that has ended": {state: stateLanded, want: report, without: resume},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t).in("first")
			f.init()

			if tc.state != "" {
				f.setTasks(map[string]string{ref: tc.state})
			}

			if tc.session != "" {
				f = f.in(tc.session)
			}

			out := f.cmd("status")
			action := f.action(out)
			assert.True(t, strings.HasSuffix(out, "\nACTION "+action+"\n"), out)

			action = strings.ReplaceAll(action, f.reference(""), "REFERENCES")
			assert.Contains(t, action, tc.want)
			assert.NotContains(t, action, tc.without)
		})
	}
}

func TestNextKeepsListApartFromAction(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	f.triage(row(ref))

	out := f.call("next")
	assert.Len(t, f.launches(out.stdout), 1)
	assert.Contains(t, f.action(out.stderr), "Start one agent per object")

	out = f.call("next")
	assert.JSONEq(t, "[]", out.stdout)
	assert.Contains(t, f.action(out.stderr), "No task started. Triage each task")
	assert.Contains(t, f.action(out.stderr), "End the turn")
}

func TestStatusNamesStuckTask(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	f.setTasks(map[string]string{ref: statePending, otherRef: stateNoted})
	f.edit(func(st *state) { st.Tasks[ref].After = []string{otherRef} })

	out := f.cmd("status")
	assert.Contains(t, out, "\nstuck "+ref+" waits for noted "+otherRef+" | t\n")
	assert.Contains(t, f.action(out), "Note each task of a stuck line")
}

func TestStatusNamesCycle(t *testing.T) {
	t.Parallel()

	const waiting = "APP-0001"

	f := newFixture(t)
	f.init()
	f.setTasks(map[string]string{ref: statePending, otherRef: statePending, waiting: statePending})
	f.edit(func(st *state) {
		st.Tasks[ref].After = []string{otherRef}
		st.Tasks[otherRef].After = []string{ref}
		st.Tasks[waiting].After = []string{ref}
	})

	out := f.cmd("status")
	assert.Contains(t, out, "\nstuck "+ref+" waits for "+otherRef+", which waits for "+ref+" | t\n")
	assert.Contains(t, out, "\nstuck "+otherRef+" waits for "+ref+", which waits for "+otherRef+" | t\n")
	assert.NotContains(t, out, "stuck "+waiting)

	action := f.action(out)
	assert.Contains(t, action, "a stuck line of aven-ultra close status")
	assert.Contains(t, action, "Load the row of one of them again with aven-ultra close triage")
	assert.NotContains(t, action, "noted")
}

func TestStatusNamesCycleOfLastTask(t *testing.T) {
	t.Parallel()

	const unrelated = "APP-0001"

	f := newFixture(t)
	f.init()
	f.setTasks(map[string]string{ref: statePending, otherRef: statePending, unrelated: stateInflight})
	f.edit(func(st *state) {
		st.Tasks[ref].Last = true
		st.Tasks[otherRef].After = []string{ref}
	})

	// The cycle does not include the started task, although the task marked
	// last also waits for it.
	out := f.cmd("status")
	assert.Contains(t, out, "\nstuck "+ref+" waits for "+otherRef+", which waits for "+ref+" | t\n")
	assert.Contains(t, out, "\nstuck "+otherRef+" waits for "+ref+", which waits for "+otherRef+" | t\n")

	f.edit(func(st *state) { st.Tasks[unrelated].State = stateLanded })
	assert.Empty(t, f.next())
	assert.Contains(t, f.action(f.cmd("status")), "load its row with last set to false")

	// The remedy of the action repairs the cycle.
	f.triage(map[string]any{"ref": otherRef, "after": []string{ref}, "last": true})
	assert.NotContains(t, f.cmd("status"), "stuck")
	assert.Equal(t, []string{ref}, f.next())
}

func TestStatusPrintsConfig(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		flags []string
		want  []string
	}{
		"the defaults": {
			want: []string{"models: none", "check: none", "health: none", "step timeout: 60m00s"},
		},
		"every flag": {
			flags: []string{
				"--check", "sh check.sh", "--health", "true", "--step-timeout", "90",
				"--model", "default=opus", "--model", "fixer=opus", "--model", "implementer=fable",
			},
			want: []string{
				"check: sh check.sh", "health: true", "step timeout: 1m30s",

				// The line does not follow the order of the flags.
				"models: implementer=fable fixer=opus default=opus",
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.init(tc.flags...)
			assert.Subset(t, strings.Split(f.cmd("status"), "\n"), tc.want)
		})
	}
}

func TestStatusMarksEndedRun(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()

	marked := func() bool { return slices.Contains(strings.Split(f.cmd("status"), "\n"), endedLine) }
	assert.True(t, marked(), "a run without a task")

	for _, state := range []string{stateLanded, stateNoted, stateClosed} {
		f.setTasks(map[string]string{ref: state})
		assert.True(t, marked(), state)
	}

	for _, state := range unfinishedStates {
		f.setTasks(map[string]string{ref: state, otherRef: stateLanded})
		assert.False(t, marked(), state)
	}
}

func TestStatusPrintsLandingTimes(t *testing.T) {
	t.Parallel()

	landing := func(n int, result string, check, commit float64) landingRecord {
		times := map[string]float64{stepCheck: check, stepCommit: commit}
		maps.DeleteFunc(times, func(_ string, took float64) bool { return took == 0 })

		return landingRecord{Ref: fmt.Sprintf("APP-000%d", n), Result: result, Times: times}
	}

	// Only the landings that landed a task count for the medians. Their
	// checks took 80, 90, and 85.4 seconds.
	landings := []landingRecord{
		landing(1, "OK", 80, 10),
		landing(2, "CHECKFAIL", 9000, 0),
		landing(3, "OK", 90, 20),
		landing(4, "COMMITFAIL", 85, 9000),
		landing(5, "OK", 0, 710),
		landing(6, "OK", 85.4, 16),
	}

	tests := map[string]struct {
		landings []landingRecord
		want     []string
	}{
		"no landing": {want: []string{}},
		"a failed landing gives no median": {
			landings: landings[1:2],
			want:     []string{"landing APP-0002 CHECKFAIL: check=150m00s"},
		},
		"the medians and the last five landings": {
			landings: landings,
			want: []string{
				"median landing: check=1m25s commit=18s",
				"landing APP-0002 CHECKFAIL: check=150m00s",
				"landing APP-0003 OK: check=1m30s commit=20s",
				"landing APP-0004 COMMITFAIL: check=1m25s commit=150m00s",
				"landing APP-0005 OK: commit=11m50s",
				"landing APP-0006 OK: check=1m25s commit=16s",
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.init()
			f.edit(func(st *state) { st.Landings = tc.landings })

			found := slices.DeleteFunc(strings.Split(f.cmd("status"), "\n"), func(line string) bool {
				return !strings.HasPrefix(line, "median landing") && !strings.HasPrefix(line, "landing ")
			})
			assert.Equal(t, tc.want, found)
		})
	}
}

func TestWatchRunsUntilRunChanges(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		state string
		args  []string
		want  string
	}{
		"a pending task lands": {state: statePending, args: []string{"set", ref, stateLanded}, want: watchEnded},
		"the noted task was running": {
			state: stateInflight,
			args:  []string{"set", ref, stateNoted, "--note", note},
			want:  watchEnded,
		},
		"a proposed task closes": {
			state: stateProposed,
			args:  []string{"set", ref, stateClosed, "--note", note},
			want:  watchEnded,
		},
		"an approved task lands": {state: stateApproved, args: []string{"set", ref, stateLanded}, want: watchEnded},

		// No file system has this much free space.
		"the disk runs low": {
			state: stateInflight, args: []string{"config", "--disk-floor-gb", "1e12"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.init("--disk-floor-gb", "0")
			f.setTasks(map[string]string{ref: tc.state})

			found := f.watchUntil(tc.args...)
			require.Len(t, found, 1)

			if tc.want != "" {
				assert.Equal(t, tc.want, found[0])
			} else {
				assert.Regexp(t, diskPattern("DISK "+f.repo, true, ""), found[0])
			}
		})
	}
}

func TestWatchRefusesInterval(t *testing.T) {
	t.Parallel()

	// The run has ended, so a watch command that takes the interval ends
	// too.
	f := newFixture(t)
	f.init()

	for _, interval := range []string{"0", "-1", "inf", "nan"} {
		assert.Contains(t, f.refused("watch", "--interval="+interval), "greater than 0", interval)
	}
}

func TestStatusOfRunWithoutConfigKeys(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init("--health", "true", "--step-timeout", "90", "--model", "implementer=fable")
	f.triage(row(ref))
	f.dropKeys("config.health", "config.stepTimeout", "config.models")
	assert.Subset(t, strings.Split(f.cmd("status"), "\n"), []string{
		"health: none", "step timeout: 60m00s", "models: none",
	})

	var agents []map[string]any

	require.NoError(t, json.Unmarshal([]byte(f.cmd("next")), &agents))
	require.Len(t, agents, 1)
	assert.NotContains(t, agents[0], "model")

	f.cmd("config", "--model", "implementer=opus")
	assert.Equal(t, map[string]string{roleImplementer: "opus"}, f.state().Config.Models)
	assert.Equal(t, "opus", f.one(f.cmd("args", ref)).agent.Model)
}
