package review

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// misc is the ref of the epic of the standalone tasks.
const misc = "APP-0100"

// accepted returns a fixture whose user accepted issues. The review of
// APP-0001 reported the first one, that of APP-0002 the second one, and so
// on.
func accepted(t *testing.T, issues ...issue) *fixture {
	t.Helper()

	f := newFixture(t)
	f.task(misc, stubTask{Title: miscEpic, IsEpic: true})

	reporters := []string{"APP-0001", "APP-0002", "APP-0003", "APP-0004"}[:len(issues)]
	f.start(reporters...)

	args := []string{"answer"}

	for n, i := range issues {
		f.result(reporters[n], approved(i))

		args = append(args, f.asks()[n].ID)
	}

	f.cmd(append(args, "Create and review")...)

	return f
}

// filed returns the refs of the tasks that the program created.
func (f *fixture) filed() []string {
	f.t.Helper()

	var found []string

	for ref := range f.db().Tasks {
		if strings.Contains(ref, "-N") {
			found = append(found, ref)
		}
	}

	slices.Sort(found)

	return found
}

// created returns the task of each settled ask.
func (f *fixture) created() []string {
	f.t.Helper()

	var found []string

	for _, a := range f.asks(askSettled) {
		found = append(found, a.Created)
	}

	return found
}

func TestFileCreatesOneLinkedTaskPerAsk(t *testing.T) {
	t.Parallel()

	second := docsIssue("--force deletes a file")
	second.Type = "fix"

	f := accepted(t, docsIssue(""), second)

	out := f.cmd("file", "A1", "a2")
	assert.Contains(t, out, `FILED APP-N001 for A1 type=docs epic=APP-0100 "Docs name a removed flag"`+"\n")
	assert.Equal(t, &stubTask{
		Title: "Docs name a removed flag", Project: "app", Status: "inbox", Priority: "none", Labels: []string{"docs"},
		Description: "## Observed\nx\n", Metadata: map[string]string{}, Epic: misc, Related: []string{"APP-0001"},
	}, f.shown("APP-N001"))

	// The command created the label, because aven did not know it.
	task := f.shown("APP-N002")
	assert.Equal(t, "--force deletes a file", task.Title)
	assert.Equal(t, []string{"fix"}, task.Labels)
	assert.Equal(t, []string{"APP-0002"}, task.Related)

	assert.Equal(t, map[string]string{
		"APP-0001": stateReviewed, "APP-0002": stateReviewed, "APP-N001": statePending, "APP-N002": statePending,
	}, f.states())
	assert.Equal(t, []string{"APP-N001", "APP-N002"}, f.created())
	assert.Equal(
		t,
		"- Filed APP-N001 (docs, epic APP-0100) for A1 from the review of APP-0001: Docs name a removed flag\n"+
			"- Filed APP-N002 (fix, epic APP-0100) for A2 from the review of APP-0002: --force deletes a file\n",
		f.read(f.run, "notes.md"),
	)
}

func TestMergeFilesOneTaskForSeveralReports(t *testing.T) {
	t.Parallel()

	second := docsIssue("A flag of the docs is gone")
	second.Description = "Summary.\n\n## Observed\ny\n\n```sh\n# a comment\n```\n\n### Detail\nz"

	f := accepted(t, docsIssue(""), second)
	f.cmd("file", "A1", "A2", "--merge")

	// The headings of the second report lie under its own heading, and the
	// comment in its code block is not a heading.
	task := f.shown("APP-N001")
	assert.Equal(t, "Docs name a removed flag", task.Title)
	assert.Equal(t, []string{"APP-0001", "APP-0002"}, task.Related)
	assert.Equal(
		t,
		"## Observed\nx\n\n## Additional reports\n\nOther reports name the same issue. They can hold facts that"+
			" the earlier sections do not hold.\n\n### Report from the review of APP-0002\n\nTitle: A flag of the docs is gone\n\n"+
			"Summary.\n\n#### Observed\ny\n\n```sh\n# a comment\n```\n\n##### Detail\nz\n",
		task.Description,
	)
	assert.Equal(t, []string{"APP-N001", "APP-N001"}, f.created())
	assert.Contains(t, f.read(f.run, "notes.md"), "for A1, A2 from the review of APP-0001, APP-0002")
}

func TestNested(t *testing.T) {
	t.Parallel()

	tests := map[string]struct{ text, want string }{
		"headings":        {text: "# a\n##### b\n#c\n##", want: "### a\n###### b\n#c\n####"},
		"a longer fence":  {text: "````\n```\n# a\n````\n# b", want: "````\n```\n# a\n````\n### b"},
		"tildes":          {text: "~~~\n```\n# a\n~~~ x\n~~~\n# b", want: "~~~\n```\n# a\n~~~ x\n~~~\n### b"},
		"an indented one": {text: "    ```\n# a", want: "    ```\n### a"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, nested(tc.text, 2))
		})
	}
}

func TestSecondChangeTakesEpicOfItsTask(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		prepare func(f *fixture)
		issue   issue
		want    string
	}{
		"the epic of the task": {
			issue: splitIssue(""), want: "APP-0200",
			prepare: func(f *fixture) { f.change("APP-0001", func(t *stubTask) { t.Epic = "APP-0200" }) },
		},
		// The user turned the task into an epic after its review.
		"the task itself": {
			issue: splitIssue(""), want: "APP-0001",
			prepare: func(f *fixture) { f.change("APP-0001", func(t *stubTask) { t.IsEpic = true }) },
		},
		"a closed epic": {
			issue: splitIssue(""), want: misc,
			prepare: func(f *fixture) { f.change("APP-0001", func(t *stubTask) { t.Epic = "APP-0201" }) },
		},
		"an issue outside the task": {
			issue: docsIssue(""), want: misc,
			prepare: func(f *fixture) { f.change("APP-0001", func(t *stubTask) { t.Epic = "APP-0200" }) },
		},
		"a task that moved": {
			issue: splitIssue(""), want: misc,
			prepare: func(f *fixture) {
				f.move("APP-0001")
				f.change("OTH-0001", func(t *stubTask) { t.Epic = "OTH-0202" })
			},
		},
		"an epic that moved": {
			issue: splitIssue(""), want: misc,
			prepare: func(f *fixture) { f.change("APP-0001", func(t *stubTask) { t.Epic = "OTH-0202" }) },
		},
		"a missing task": {
			issue: splitIssue(""), want: misc, prepare: func(f *fixture) { f.forget("APP-0001") },
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := accepted(t, tc.issue)
			f.task("APP-0200", stubTask{IsEpic: true})
			f.task("APP-0201", stubTask{IsEpic: true, Status: "done"})
			f.task("OTH-0202", stubTask{IsEpic: true, Project: "other"})
			tc.prepare(f)
			f.cmd("file", "A1")

			task := f.shown("APP-N001")
			assert.Equal(t, tc.want, task.Epic)

			// The epic link already ties the task to its epic.
			assert.NotContains(t, task.Related, tc.want)
		})
	}
}

func TestMergeTakesEpicOfLaterSecondChange(t *testing.T) {
	t.Parallel()

	f := accepted(t, docsIssue(""), splitIssue("b"))
	f.task("APP-0200", stubTask{IsEpic: true})
	f.change("APP-0002", func(t *stubTask) { t.Epic = "APP-0200" })
	f.cmd("file", "A1", "A2", "--merge")
	assert.Equal(t, "APP-0200", f.shown("APP-N001").Epic)

	// The next reviser of the task removes the moved change.
	assert.Equal(t, statePending, f.states()["APP-0002"])

	answers := f.state().Tasks["APP-0002"].Answers
	require.Len(t, answers, 1)
	assert.Equal(t, `The review found a second change in this task: "b".`, answers[0].Question)
	assert.Contains(t, answers[0].Answer, "to the new task APP-N001")
}

func TestFileRefusesBeforeItsFirstWrite(t *testing.T) {
	t.Parallel()

	f := accepted(t, docsIssue(""), docsIssue("b"))
	f.task("OTH-0203", stubTask{Project: "other", IsEpic: true})
	f.edit(func(st *state) { st.Asks[1].Data.Type = "" })

	assert.Contains(t, f.refused("file", "A1", "--epic", "OTH-0203"), "the epic OTH-0203 belongs to the project other")
	assert.Contains(t, f.refused("file", "A1", "--epic", "APP-0001"), "APP-0001 is not an open epic")
	assert.Contains(t, f.refused("file", "A1", "A1"), "names the ask A1 twice")
	assert.Contains(t, f.refused("file", "A1", "A2"), "did not give a type for A2")

	f.change(misc, func(t *stubTask) { t.Status = "done" })
	assert.Contains(t, f.refused("file", "A1"), "aven edit APP-0100 --status inbox")
	f.forget(misc)
	assert.Contains(t, f.refused("file", "A1"), "File it with `aven add --project app Miscellaneous --epic`")

	f.task("APP-0200", stubTask{IsEpic: true})

	description := f.state().Asks[1].Data.File
	require.NoError(t, os.Remove(description))

	args := []string{"file", "A1", "--type", "perf", "A2", "--epic", "app-0200"}
	assert.Contains(t, f.refused(args...), "the description of the ask A2 is not readable")
	f.failNext("label")
	f.write("## Observed\nb\n", description)
	f.refused(args...)
	assert.Empty(t, f.filed())
	assert.Empty(t, f.read(f.run, "notes.md"))

	// The flag types only the issue without a type of its own.
	f.cmd(args...)
	assert.Equal(t, []string{"docs"}, f.shown("APP-N001").Labels)
	assert.Equal(t, []string{"perf"}, f.shown("APP-N002").Labels)
	assert.Equal(t, "APP-0200", f.shown("APP-N002").Epic)
}

func TestFileTakesOnlyAcceptedIssues(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.result("APP-0001", withIssues(docsIssue(""), docsIssue("b")))
	assert.Contains(t, f.refused("file", "A1"), "the ask A1 is not an issue ask")
	assert.Contains(t, f.refused("add", "APP-0001", "--issue", "A1"), "the ask A1 is open, not accepted")
	assert.Contains(t, f.refused("file", "A2"), "the user has not accepted the ask A2")
	f.cmd("answer", "A3", "Skip")
	assert.Contains(t, f.refused("file", "A3"), "settled without a task: Skip")
}

func TestSecondFileContinuesAfterError(t *testing.T) {
	t.Parallel()

	f := accepted(t, docsIssue(""), docsIssue("b"), docsIssue("c"))
	f.failNext("add")
	assert.Contains(t, f.refused("file", "A1", "A2", "--merge"), "the stub fails add one time")
	assert.Empty(t, f.filed())

	for _, failing := range []string{"epic", "related"} {
		f.failNext(failing)
		assert.Contains(t, f.refused("file", "A1", "A2", "--merge"), "one time")
		assert.Equal(t, []string{"APP-N001"}, f.filed())
		assert.Len(t, f.asks(askAccepted), 3)
	}

	assert.Contains(t, f.refused("file", "A1", "A3"), "Finish it first with file A1 A2 --merge")

	// The queue of the run adds the new task before the second call.
	f.cmd("next")
	assert.Equal(t, stateInflight, f.states()["APP-N001"])
	f.cmd("file", "A1", "A2", "--merge")
	assert.Equal(t, []string{"APP-N001"}, f.filed())
	assert.Equal(t, []string{"APP-0001", "APP-0002"}, f.shown("APP-N001").Related)
	assert.Equal(t, stateInflight, f.states()["APP-N001"])

	// The task carries the issue itself, so its reviser does not get an
	// answer.
	assert.Empty(t, f.state().Tasks["APP-N001"].Answers)
	assert.Equal(t, 1, strings.Count(f.read(f.run, "notes.md"), "- Filed"))

	// A repeated batch files only the rest, and a merge does not repeat a
	// filed issue.
	assert.Contains(t, f.refused("file", "A1", "A3", "--merge"), "run add APP-N001 --issue A3")

	out := f.cmd("file", "A1", "A3")
	assert.Contains(t, out, "kept A1, which has the task APP-N001\nFILED APP-N002 for A3")
}

func TestUnfinishedTaskBlocksItsIssues(t *testing.T) {
	t.Parallel()

	f := accepted(t, docsIssue(""), docsIssue("b"), docsIssue("c"))
	f.task("APP-0300")
	f.failNext("epic")
	f.refused("file", "A1", "A2", "--merge")

	for _, args := range [][]string{
		{"add", "APP-0300", "--issue", "A1"}, {"add", "APP-N001", "--issue", "A1"}, {"defer", "A3", "A2"}, {"defer"},
	} {
		assert.Contains(
			t,
			f.refused(args...),
			"an earlier call created APP-N001 for A1, A2 and did not finish it. Finish it"+
				" first with file A1 A2 --merge, or delete it with `aven delete APP-N001`",
		)
		assert.Len(t, f.asks(askAccepted), 3)
		assert.NotContains(t, f.states(), "APP-0300")
		assert.Len(t, f.notes("APP-0003"), 1, "the note of the passed review")
	}

	// The other issues do not wait for the unfinished task. The caller can
	// finish the task by hand and record it.
	f.cmd("defer", "A3")
	f.cmd("add", "APP-N001", "--issue", "A1", "--issue", "A2")
	assert.Equal(t, []string{"APP-N001", "APP-N001", ""}, f.created())
}

// finishCommand returns the command that the error about an unfinished
// task names.
func (f *fixture) finishCommand() []string {
	f.t.Helper()

	found := regexp.MustCompile(`Finish it first with (file .*?), or`).FindStringSubmatch(f.refused("defer"))
	require.NotNil(f.t, found)

	return strings.Fields(found[1])
}

func TestPrintedCommandFinishesTaskOfStoppedCall(t *testing.T) {
	t.Parallel()

	f := accepted(t, docsIssue(""), docsIssue("b"))
	f.task("APP-0200", stubTask{IsEpic: true})
	f.edit(func(st *state) { st.Asks[0].Data.Type, st.Asks[1].Data.Type = "", "" })
	f.failNext("epic")
	f.refused("file", "A1", "A2", "--merge", "--type", "perf", "--epic", "APP-0200")

	// The command does not fall back to another epic by itself.
	command := f.finishCommand()
	f.change("APP-0200", func(t *stubTask) { t.Status = "done" })
	assert.Contains(t, f.refused(command...), "APP-0200 is not an open epic")
	f.change("APP-0200", func(t *stubTask) { t.Status = "inbox" })
	assert.Contains(t, f.cmd(command...), "FILED APP-N001 for A1 A2 type=perf epic=APP-0200")
	assert.Contains(t, f.read(f.run, "notes.md"), "- Filed APP-N001 (perf, epic APP-0200)")
}

func TestReplacedEpicOutlivesSecondError(t *testing.T) {
	t.Parallel()

	f := accepted(t, docsIssue(""), docsIssue("b"))
	f.task("APP-0200", stubTask{IsEpic: true})

	// The last call stops at the first task, and it replaces both epics.
	for _, args := range [][]string{{"file", "A1"}, {"file", "A2"}, {"file", "A1", "A2", "--epic", "APP-0200"}} {
		f.failNext("epic")
		f.refused(args...)
	}

	for _, ref := range []string{"APP-N001", "APP-N002"} {
		assert.Contains(t, f.cmd(f.finishCommand()...), "FILED "+ref+" ")
		assert.Equal(t, "APP-0200", f.shown(ref).Epic)
	}
}

func TestFileKeepsEpicThatReviserChose(t *testing.T) {
	t.Parallel()

	f := accepted(t, docsIssue(""))
	f.task("APP-0200", stubTask{IsEpic: true})
	f.failNext("epic")
	f.refused("file", "A1")
	f.change("APP-N001", func(t *stubTask) { t.Epic = "APP-0200" })
	assert.Contains(t, f.cmd("file", "A1"), "epic=APP-0200")
}

func TestSplitOfTaskThatMovedBecomesNote(t *testing.T) {
	t.Parallel()

	for ref, args := range map[string][]string{
		"APP-0300": {"add", "APP-0300", "--issue", "A1", "--issue", "A2"},
		"APP-N001": {"file", "A1", "A2", "--merge"},
	} {
		t.Run(args[0], func(t *testing.T) {
			t.Parallel()

			f := accepted(t, splitIssue("one"), splitIssue("two"))
			f.move("APP-0001")
			f.move("APP-0002")
			f.task("APP-0300", stubTask{Metadata: map[string]string{"review": "1"}})

			// The first note passes, and the second note fails.
			f.failNext("note 1")
			assert.Contains(t, f.refused(args...), "aven note")
			assert.Equal(t, []string{"A1", "A2"}, ids(f.asks(askAccepted)))
			assert.NotContains(t, f.states(), ref)
			assert.Empty(t, f.read(f.run, "notes.md"))

			assert.Contains(t, f.cmd(args...), "SPLIT APP-0001 got the split of "+ref+" as a note\n"+
				"SPLIT APP-0002 got the split of "+ref+" as a note\n")
			assert.Equal(t, stateReviewed, f.states()["APP-0001"])

			for moved, title := range map[string]string{"OTH-0001": "one", "OTH-0002": "two"} {
				assert.Equal(t, []string{
					"Review 1 passed. s",
					"The review found a second change in this task: \"" + title + "\".\n\nThe user moved that change to the new" +
						" task " + ref + ". Remove its content from this task, and link the two tasks.",
				}, f.notes(moved))
			}

			assert.Equal(t, []string{ref}, refs(f.launch()))
		})
	}
}

func TestDeletedTaskReleasesItsIssues(t *testing.T) {
	t.Parallel()

	f := accepted(t, docsIssue(""), docsIssue("b"), docsIssue("c"), docsIssue("d"))
	f.task("APP-0300")
	f.failNext("epic")
	f.refused("file", "A1", "A2", "A3", "A4", "--merge")
	assert.Contains(t, f.refused("file", "A1", "A2"), "`aven delete APP-N001`")

	// A failed read does not lead to a second task for one issue.
	f.failNext("show")
	assert.Contains(t, f.refused("file", "A1"), "did not finish it")
	f.change("APP-N001", func(t *stubTask) { t.Deleted = true })
	f.cmd("defer", "A4")
	f.cmd("add", "APP-0300", "--issue", "A3")
	f.cmd("file", "A1")
	f.cmd("file", "A2")
	assert.Equal(t, []string{"APP-N002", "APP-N003", "APP-0300", ""}, f.created())
	assert.Equal(t, "b", f.shown("APP-N003").Title)
}

func TestFileWithoutItsTasks(t *testing.T) {
	t.Parallel()

	f := accepted(t, docsIssue(""), docsIssue("b"))
	f.failNext("epic")
	f.refused("file", "A1")
	f.forget("APP-N001")
	assert.Contains(
		t,
		f.refused("file", "A1"),
		"aven does not show the new task APP-N001 of A1. Run the command again, or"+
			" drop the issue with defer A1",
	)
	assert.Empty(t, f.filed())
	f.cmd("defer", "A1")

	// The new task does not link to a deleted reporter.
	f.change("APP-0002", func(t *stubTask) { t.Deleted = true })
	assert.Contains(t, f.call("file", "A2").stderr, "APP-0002 does not exist any more, so APP-N001 has no link to it")
	assert.Empty(t, f.shown("APP-N001").Related)
}

func TestIssueSentToTaskReachesItsReviser(t *testing.T) {
	t.Parallel()

	for name, status := range map[string]string{"of the run": "todo", "outside the run": "active"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := accepted(t, docsIssue(""))
			f.task("APP-0005", stubTask{Status: status})

			if status == "todo" {
				f.launch()
				f.result("APP-0005", approved())
			}

			f.cmd("add", "APP-0005", "--issue", "A1")
			assert.Equal(t, stateReviewed, f.states()["APP-0001"])

			l := f.launchOne()
			assert.Equal(t, "APP-0005", l.Task.Ref)
			assert.Equal(t, []userAnswer{
				{
					Question: "The review of APP-0001 found the issue \"Docs name a removed flag\":\n\n## Observed\nx",
					Answer: "The user sent this issue to this task. Make sure the task covers it, and drop each point that the" +
						" task already settles.",
				},
			}, l.Task.Resume.Answers)
		})
	}
}

func TestDeferNotesIssueSentToWaitingTask(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001", "APP-0002")
	f.result("APP-0002", asking(retryQuestion()))
	f.result("APP-0001", approved(docsIssue("")))
	f.cmd("answer", "A2", "Create and review")
	f.cmd("add", "APP-0002", "--issue", "A2")
	f.cmd("defer")
	assert.Equal(t, stateNoted, f.states()["APP-0002"])
	assert.Contains(t, f.lastNote("APP-0002"), "\"Docs name a removed flag\":\n\n## Observed")
}
