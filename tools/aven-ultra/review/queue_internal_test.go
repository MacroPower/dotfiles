package review

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNextTakesQueue(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		flags []string
		want  []string
	}{
		"open tasks without the marker": {want: []string{"APP-0008", "APP-0001", "APP-0009", "APP-0010"}},
		"status":                        {flags: []string{"--status", "active"}, want: []string{"APP-0003"}},
		"priority and label": {
			flags: []string{"--priority", "high", "--label", "bug"}, want: []string{"APP-0008"},
		},
		// aven takes a ref in lowercase, and it prints the ref in uppercase.
		"epics": {
			flags: []string{"--epic", "app-0002", "--epic", "APP-0012"}, want: []string{"APP-0009", "APP-0010"},
		},
		"epic and label": {
			flags: []string{"--epic", "APP-0002", "--label", "bug"}, want: []string{"APP-0009"},
		},
		"pass 2": {
			flags: []string{"--pass", "2", "--limit", "9"},
			want:  []string{"APP-0008", "APP-0001", "APP-0005", "APP-0009", "APP-0010"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			// A marker that is not a number counts as 0.
			f.task("APP-0001", stubTask{Metadata: map[string]string{"review": "pending"}})
			f.task("APP-0002", stubTask{IsEpic: true})
			f.task("APP-0003", stubTask{Status: "active"})
			f.task("APP-0004", stubTask{Status: "done", Epic: "APP-0002"})
			f.task("APP-0005", stubTask{Metadata: map[string]string{"review": "1"}})
			f.task("APP-0006", stubTask{Deleted: true})
			f.task("OTH-0007", stubTask{Project: "other"})
			f.task("APP-0008", stubTask{Status: "inbox", Priority: "high", Labels: []string{"bug"}})
			f.task("APP-0009", stubTask{Epic: "APP-0002", Labels: []string{"bug"}})
			f.task("APP-0010", stubTask{Epic: "APP-0012"})
			f.task("APP-0011", stubTask{Metadata: map[string]string{"review": "2"}})
			f.task("APP-0012", stubTask{IsEpic: true})
			f.init(tc.flags...)
			assert.Equal(t, tc.want, refs(f.launch()))
		})
	}
}

func TestNextStartsLimitByPriority(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001", stubTask{Priority: "low"})
	f.task("APP-0002", stubTask{Priority: "urgent"})
	f.task("APP-0003", stubTask{Priority: "high"})
	f.init("--limit", "2")
	assert.Equal(t, []string{"APP-0002", "APP-0003"}, refs(f.launch()))
	assert.Equal(t, statePending, f.states()["APP-0001"])

	found, action := f.launches(f.cmd("next"))
	assert.Empty(t, found)
	assert.Contains(t, action, "End the turn. 2 agents run")
}

func TestManualRunHoldsOnlyAddedTasks(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001")
	f.task("APP-0002", stubTask{Metadata: map[string]string{"review": "3"}})
	f.init("--manual")
	assert.Empty(t, f.launch())
	f.cmd("add", "app-0002")
	assert.Equal(t, []string{"APP-0002"}, refs(f.launch()))
}

func TestTaskFiledDuringRunJoinsIt(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001", stubTask{IsEpic: true})
	f.task("APP-0002", stubTask{Epic: "APP-0001"})
	f.init("--epic", "APP-0001")
	f.launch()
	f.task("APP-0003", stubTask{Epic: "APP-0001"})
	assert.Contains(t, f.result("APP-0002", approved()), "ACTION Run `aven-ultra review next`")
	assert.Equal(t, []string{"APP-0003"}, refs(f.launch()))
}

func TestRunEndsWithNotedTask(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001")
	f.task("APP-0002", stubTask{Metadata: map[string]string{"review": "1"}})
	f.init("--pass", "2")
	f.launch()

	// Neither task then has a count of 2, and the run holds both.
	f.result("APP-0001", approved())
	f.result("APP-0002", result{Status: statusUnconverged, Findings: []finding{majorFinding()}})
	assert.Contains(t, f.cmd("status"), "\nended:")

	found, action := f.launches(f.cmd("next"))
	assert.Empty(t, found)
	assert.Equal(t, "The run has ended. Write the report.", action)
}

func TestTaskThatLeavesQueueOutsideRun(t *testing.T) {
	t.Parallel()

	undecided := "Review decision: the review proposed to close this task as invalid, and the user has not decided. No" +
		" fault."

	tests := map[string]struct {
		leave func(f *fixture)
		res   result
		// asked is the question of the warning.
		asked string
		// ref names the task after it left.
		ref   string
		state string
		notes []string
	}{
		"closed with a question": {
			leave: func(f *fixture) { f.change("APP-0001", func(t *stubTask) { t.Status = "done" }) },
			res:   asking(retryQuestion()), asked: "Should the client retry?",
			ref: "APP-0001", state: stateClosed, notes: []string{unanswered},
		},
		"moved with a question": {
			leave: func(f *fixture) { f.move("APP-0001") },
			res:   asking(retryQuestion()), asked: "Should the client retry?",
			ref: "OTH-0001", state: stateNoted, notes: []string{unanswered},
		},
		"moved with a close": {
			leave: func(f *fixture) { f.move("APP-0001") },
			res:   closing(kindInvalid, "No fault.", ""), asked: "Close this task as invalid? No fault.",
			ref: "OTH-0001", state: stateNoted, notes: []string{undecided},
		},
		"deleted": {
			leave: func(f *fixture) { f.change("APP-0001", func(t *stubTask) { t.Deleted = true }) },
			res:   asking(retryQuestion()), asked: "Should the client retry?",
			ref: "APP-0001", state: stateClosed,
		},
	}
	for name, tc := range tests {
		for _, command := range []string{"next", "asks"} {
			t.Run(name+" at "+command, func(t *testing.T) {
				t.Parallel()

				f := started(t, "APP-0001")
				f.result("APP-0001", tc.res)
				tc.leave(f)

				out := f.call(command)
				assert.Contains(t, out.stderr, "aven-ultra: warning: APP-0001 ")
				assert.Contains(
					t,
					out.stderr,
					"ends the question A1 without an answer. Tell the user: \""+tc.asked+"\"\n",
				)
				assert.Equal(t, tc.state, f.states()["APP-0001"])
				assert.Equal(t, tc.notes, f.notes(tc.ref))
				assert.Empty(t, f.asks())
				assert.Contains(t, f.cmd("status"), "\nended:")
			})
		}
	}
}

func TestCommandsPrintTitleOfAven(t *testing.T) {
	t.Parallel()

	const title = "a title that fits the problem"

	retitled := func(ref string) func(f *fixture) {
		return func(f *fixture) {
			f.change(ref, func(t *stubTask) { t.Title = title })
		}
	}

	tests := map[string]struct {
		change func(f *fixture)
		want   string
	}{
		"retitled": {change: retitled("APP-0001"), want: title},
		"moved and retitled": {
			change: func(f *fixture) {
				f.move("APP-0001")
				retitled("OTH-0001")(f)
			},
			want: title,
		},
		"deleted and retitled": {
			change: func(f *fixture) {
				f.change("APP-0001", func(t *stubTask) { t.Title, t.Deleted = title, true })
			},
			want: title,
		},
		"unknown to aven": {
			change: func(f *fixture) { f.forget("APP-0001") },
			want:   "title of APP-0001",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// The task has settled, so no later launch reads its title.
			f := started(t, "APP-0001")
			f.result("APP-0001", approved(docsIssue("")))
			tc.change(f)

			assert.Contains(t, f.cmd("status"), "\nreviewed APP-0001 \""+tc.want+"\"\n")

			f.edit(func(st *state) { st.Tasks["APP-0001"].Title = "title of APP-0001" })

			got, _ := f.batch()
			require.Len(t, got.Asks, 1)
			assert.Equal(t, tc.want, got.Asks[0]["title"])

			f.edit(func(st *state) { st.Tasks["APP-0001"].Title = "title of APP-0001" })
			assert.Contains(t, f.cmd("asks", "--short"), "A1 issue APP-0001 \""+tc.want+"\": ")
		})
	}
}

func TestStatusPrintsTitleOfInflightTask(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.change("APP-0001", func(t *stubTask) { t.Title = "a title that fits the problem" })
	assert.Contains(t, f.cmd("status"), "\ninflight APP-0001 0m \"a title that fits the problem\"\n")
}

func TestDependentStartsAfterDependencySettles(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001", stubTask{Priority: "low"})
	f.task("APP-0002", stubTask{Priority: "urgent", DependsOn: []string{"APP-0001"}})
	f.task("APP-0003")
	f.init()

	// APP-0002 comes first by priority, and it waits for APP-0001.
	assert.Equal(t, []string{"APP-0001", "APP-0003"}, refs(f.launch()))
	assert.Contains(t, f.cmd("status"), "\npending APP-0002 \"title of APP-0002\" (waits for APP-0001)\n")

	found, action := f.launches(f.cmd("next"))
	assert.Empty(t, found)
	assert.Contains(t, action, "End the turn. 2 agents run")

	f.result("APP-0003", approved())
	assert.Contains(t, f.next(), "End the turn. 1 agent runs")
	assert.Contains(t, f.result("APP-0001", approved()), "aven-ultra review next")
	assert.Equal(t, []string{"APP-0002"}, refs(f.launch()))
}

func TestHeldTaskLeavesSlotToLowerPriority(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001", stubTask{Priority: "low"})
	f.task("APP-0002", stubTask{Priority: "urgent", DependsOn: []string{"APP-0001"}})
	f.init("--limit", "1")
	assert.Equal(t, []string{"APP-0001"}, refs(f.launch()))
	assert.Contains(t, f.next(), "End the turn. 1 agent runs")
}

func TestDependencyThatWaitsForUserHoldsBackDependent(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001")
	f.task("APP-0002", stubTask{DependsOn: []string{"APP-0001"}})
	f.init()
	assert.Equal(t, []string{"APP-0001"}, refs(f.launch()))
	f.result("APP-0001", asking(retryQuestion()))

	found, action := f.launches(f.cmd("next"))
	assert.Empty(t, found)
	assert.Regexp(t, "^ask:", action)
	f.cmd("asks")
	assert.Contains(t, f.cmd("answer", "A1", "Retry"), "aven-ultra review next")

	// The answer sends APP-0001 back to pending, and it starts first.
	assert.Equal(t, []string{"APP-0001"}, refs(f.launch()))
	f.result("APP-0001", approved())
	assert.Equal(t, []string{"APP-0002"}, refs(f.launch()))
}

func TestTaskWaitsForInflightDependent(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001")
	f.task("APP-0002")
	f.init("--manual")
	f.cmd("add", "APP-0002")
	f.launch()

	// A reviser of APP-0002 links it to APP-0001.
	f.change("APP-0002", func(t *stubTask) { t.DependsOn = []string{"APP-0001"} })
	f.cmd("add", "APP-0001")

	found, action := f.launches(f.cmd("next"))
	assert.Empty(t, found)
	assert.Contains(t, action, "End the turn")
	f.result("APP-0002", approved())
	assert.Equal(t, []string{"APP-0001"}, refs(f.launch()))

	// A settled dependency does not hold a task back.
	f.result("APP-0001", approved())
	f.cmd("add", "APP-0002")
	assert.Equal(t, []string{"APP-0002"}, refs(f.launch()))
}

func TestDependencyOutsideRunHoldsNothingBack(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001", stubTask{Status: "active"})
	f.task("APP-0002", stubTask{DependsOn: []string{"APP-0001"}})
	f.task("APP-0003")
	f.init()
	assert.Equal(t, []string{"APP-0002", "APP-0003"}, refs(f.launch()))
}

func TestAddRefuses(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001", stubTask{IsEpic: true})
	f.task("APP-0002", stubTask{Status: "canceled"})
	f.task("OTH-0003", stubTask{Project: "other"})
	f.init("--manual")
	assert.Contains(t, f.refused("add", "APP-0001"), "APP-0001 is an epic")
	assert.Contains(t, f.refused("add", "APP-0002"), "APP-0002 is canceled")
	assert.Contains(t, f.refused("add", "OTH-0003"), "belongs to the project other")
	assert.Contains(t, f.refused("add", "APP-9999"), "does not know the task APP-9999")
	assert.Empty(t, f.states())
}

func TestAddOfSettledTaskKeepsCount(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	assert.Contains(t, f.cmd("add", "APP-0001"), "kept APP-0001, which is inflight\n")
	f.result("APP-0001", approved())
	assert.Contains(t, f.cmd("add", "APP-0001"), "added APP-0001 again, for another review\n")
	assert.Equal(t, statePending, f.states()["APP-0001"])
	f.launch()
	f.result("APP-0001", approved())
	assert.Equal(t, "1", f.shown("APP-0001").Metadata["review"])
}
