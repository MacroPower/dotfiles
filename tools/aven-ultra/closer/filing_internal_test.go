package closer

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// miscRef is the Miscellaneous epic of the project.
	miscRef = "APP-0100"

	// ownEpicRef is the epic of the task that reported the entries, and
	// flagEpic is another epic of the project.
	ownEpicRef = "APP-0200"
	flagEpic   = "APP-0300"

	// filed1 and filed2 are the refs of the tasks that the command creates.
	filed1 = "APP-N001"
	filed2 = "APP-N002"

	// leftOutText ends each line about a task that the default filters keep
	// out of the run.
	leftOutText = " The queue filters of the run leave it out: the run skips the status backlog."
)

// fixEntry returns an entry whose title starts as a flag does and whose
// description holds text that a shell changes.
func fixEntry() newTask {
	return newTask{
		Title: "--force deletes a file", Type: "fix",
		Description: "A summary.\n\n## Observed\nIt runs `rm $HOME` \u2026",
	}
}

func featEntry() newTask {
	return newTask{Title: "Add a flag", Type: "feat", Description: "Another summary."}
}

// newReport returns a run whose task ref reported the fix entry and the
// feat entry as defects, and the file of its result.
func newReport(t *testing.T) (*fixture, string) {
	t.Helper()

	f := newFixture(t)
	f.running()
	f.labels("fix", "feat")
	f.aven(miscRef, &stubTask{Title: miscEpic, IsEpic: true})

	file := f.reportEntries([]newTask{fixEntry(), featEntry()}, nil)

	return f, file
}

// reportEntries writes the result of a launch of the task ref and returns
// its path.
func (f *fixture) reportEntries(defects, followups []newTask) string {
	f.t.Helper()

	return f.encode(
		result{Ref: ref, Status: statusApproved, Defects: defects, Followups: followups}, f.tmp, "result.json",
	)
}

// filings returns each aven command that filed, labeled, or linked a task.
func (f *fixture) filings() []string {
	f.t.Helper()

	commands := []string{}

	for _, args := range f.db().Log {
		command := strings.Join(args, " ")
		if slices.Contains([]string{addArg, "epic", "related"}, args[0]) ||
			strings.HasPrefix(command, "label create ") {
			commands = append(commands, command)
		}
	}

	return commands
}

// filingOf returns the aven commands that file an entry as a task.
func filingOf(made string, entry newTask, epic string) []string {
	return []string{
		"add --project app --status backlog --label " + entry.Type + " --description-stdin -- " + entry.Title,
		"epic add " + made + " " + epic,
		"related add " + made + " " + ref,
	}
}

// runNoteLines returns the lines of the notes.md file of the run.
func (f *fixture) runNoteLines() []string {
	f.t.Helper()

	if !has(f.run, runNotes) {
		return nil
	}

	return strings.Split(strings.TrimSuffix(f.read(f.run, runNotes), "\n"), "\n")
}

func TestFileCreatesTaskOfEachEntry(t *testing.T) {
	t.Parallel()

	f, file := newReport(t)
	assert.Equal(t, "FILED APP-N001 for D1 type=fix epic=APP-0100 \"--force deletes a file\"."+leftOutText+"\n"+
		"FILED APP-N002 for D2 type=feat epic=APP-0100 \"Add a flag\"."+leftOutText+"\n", f.cmd("file", ref, file, "D1", "d2"))
	assert.Equal(
		t,
		slices.Concat(filingOf(filed1, fixEntry(), miscRef), filingOf(filed2, featEntry(), miscRef)),
		f.filings(),
	)
	assert.Equal(t, fixEntry().Description, f.db().Tasks[filed1].Description)
	assert.Equal(t, []string{
		`- Filed APP-N001 (fix, epic APP-0100), "--force deletes a file", for a defect that ` + ref + ` reported.` + leftOutText,
		`- Filed APP-N002 (feat, epic APP-0100), "Add a flag", for a defect that ` + ref + ` reported.` + leftOutText,
	}, f.runNoteLines())
}

func TestFileKeepsCharactersOfTitle(t *testing.T) {
	t.Parallel()

	const title = "Keep <a> & <b> \u2026"

	f, _ := newReport(t)
	file := f.reportEntries([]newTask{{Title: title, Type: "fix", Description: "d"}}, nil)
	assert.Equal(
		t,
		`FILED APP-N001 for D1 type=fix epic=APP-0100 "`+title+`".`+leftOutText+"\n",
		f.cmd("file", ref, file, "D1"),
	)
	assert.Equal(t, title, f.db().Tasks[filed1].Title)
	assert.Equal(t, []string{
		`- Filed APP-N001 (fix, epic APP-0100), "` + title + `", for a defect that ` + ref + ` reported.` + leftOutText,
	}, f.runNoteLines())
}

func TestFileGivesTasksTheirLabels(t *testing.T) {
	t.Parallel()

	const add = "add --project app --status backlog"

	tests := map[string]struct {
		known []string
		flags []string

		// want holds the label create commands, and labels holds the label
		// flags of each new task.
		want   []string
		labels []string
	}{
		"a type that aven does not know": {
			known:  []string{"fix"},
			want:   []string{"label create feat"},
			labels: []string{"--label fix", "--label feat"},
		},
		"labels of the flags": {
			known:  []string{"fix", "feat"},
			flags:  []string{"--label", skipLabel, "--label", "fix"},
			want:   []string{"label create self-improve"},
			labels: []string{"--label fix --label self-improve", "--label feat --label self-improve --label fix"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, file := newReport(t)
			f.labels(tc.known...)
			f.cmd(append([]string{"file", ref, file, "D1", "D2"}, tc.flags...)...)

			created, labels := []string{}, []string{}

			for _, command := range f.filings() {
				if strings.HasPrefix(command, "label") {
					created = append(created, command)
				}

				if text, ok := strings.CutPrefix(command, add+" "); ok {
					text, _, _ = strings.Cut(text, " --description-stdin")
					labels = append(labels, text)
				}
			}

			assert.Equal(t, tc.want, created)
			assert.Equal(t, tc.labels, labels)
		})
	}
}

func TestFileChoosesEpicOfEachEntry(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// own is the epic of the reporting task, or nil for none.
		own   *stubTask
		flags []string

		// defect and followup are the epics of the two new tasks.
		defect   string
		followup string
	}{
		"an open epic": {own: &stubTask{IsEpic: true}, defect: miscRef, followup: ownEpicRef},
		"a closed epic": {
			own:      &stubTask{IsEpic: true, Status: statusDone},
			defect:   miscRef,
			followup: miscRef,
		},
		"an epic of another project": {own: &stubTask{IsEpic: true, Project: "x"}, defect: miscRef, followup: miscRef},
		"no epic":                    {defect: miscRef, followup: miscRef},
		"the flag": {
			own: &stubTask{IsEpic: true}, flags: []string{"--epic", flagEpic}, defect: flagEpic, followup: flagEpic,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, _ := newReport(t)
			file := f.reportEntries([]newTask{fixEntry()}, []newTask{featEntry()})
			f.aven(flagEpic, &stubTask{IsEpic: true})

			if tc.own != nil {
				f.aven(ownEpicRef, tc.own)
				f.aven(ref, &stubTask{Epic: ownEpicRef})
			}

			f.cmd(append([]string{"file", ref, file, "D1", "F1"}, tc.flags...)...)
			assert.Equal(t, slices.Concat(
				filingOf(filed1, fixEntry(), tc.defect), filingOf(filed2, featEntry(), tc.followup),
			), f.filings())

			lines := f.runNoteLines()
			require.Len(t, lines, 2)
			assert.Contains(t, lines[1], "for a follow-up that")
		})
	}
}

func TestFileNamesFiltersThatLeaveOutTask(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		filters []string
		flags   []string

		// want holds the reasons of each of the two tasks. An empty text
		// stands for a task that the filters let in.
		want []string
	}{
		"the type of an entry": {
			filters: []string{"--any-status", "--skip-label", "fix"},
			want:    []string{"the run skips the label fix", ""},
		},
		"the status of a new task and a label of the flags": {
			filters: []string{"--status", "todo", "--skip-label", skipLabel},
			flags:   []string{"--label", skipLabel},
			want: slices.Repeat(
				[]string{"its status backlog is not todo, and the run skips the label self-improve"}, 2,
			),
		},
		// The command adds the epic after aven shows the task.
		"the epic of the flag": {
			filters: []string{"--any-status", "--skip-epic", flagEpic},
			flags:   []string{"--epic", flagEpic},
			want:    slices.Repeat([]string{"the run skips the epic APP-0300"}, 2),
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, file := newReport(t)
			f.labels("fix", "feat", skipLabel)
			f.aven(flagEpic, &stubTask{IsEpic: true})
			f.cmd(append([]string{"config"}, tc.filters...)...)

			out := f.cmd(append([]string{"file", ref, file, "D1", "D2"}, tc.flags...)...)
			printed, noted := strings.Split(strings.TrimSuffix(out, "\n"), "\n"), f.runNoteLines()
			require.Len(t, printed, len(tc.want))
			require.Len(t, noted, len(tc.want))

			for n, why := range tc.want {
				for _, line := range []string{printed[n], noted[n]} {
					if why == "" {
						assert.NotContains(t, line, "filters")

						continue
					}

					assert.True(
						t, strings.HasSuffix(line, ". The queue filters of the run leave it out: "+why+"."), line,
					)
				}
			}
		})
	}
}

func TestRunTakesNoTaskThatItFiled(t *testing.T) {
	t.Parallel()

	f, file := newReport(t)
	f.cmd("file", ref, file, "D1")

	// Someone else can file a task during the run, and the run takes it.
	f.aven(queued1, &stubTask{Status: "inbox"})
	assert.Equal(t, []string{queued1}, f.untriagedRefs())
	assert.Contains(t, f.refused("triage", f.refRows([]string{filed1})), filed1+": the run skips the status backlog")
	f.triageRefs(queued1)
}

func TestSecondFileCallFinishesTaskOfFailedCall(t *testing.T) {
	t.Parallel()

	for _, command := range []string{"epic", "related"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()

			f, file := newReport(t)
			f.fail(command)
			assert.Contains(t, f.refused("file", ref, file, "D1", "D2"), "the database is locked")
			assert.Empty(t, f.runNoteLines())
			f.pass(command)
			f.cmd("file", ref, file, "D1", "D2")
			assert.Equal(
				t,
				slices.Concat(filingOf(filed1, fixEntry(), miscRef), filingOf(filed2, featEntry(), miscRef)),
				f.filings(),
			)
			assert.Len(t, f.runNoteLines(), 2)
		})
	}
}

func TestFileCreatesNoTaskTwice(t *testing.T) {
	t.Parallel()

	f, file := newReport(t)
	f.cmd("file", ref, file, "D1", "D1")

	want := filingOf(filed1, fixEntry(), miscRef)
	assert.Equal(t, want, f.filings())

	// The result of a relaunch lists the entry at another place.
	file = f.reportEntries([]newTask{featEntry(), fixEntry()}, nil)
	assert.Equal(t, "KEPT APP-N001, which an earlier call filed for D2\n", f.cmd("file", ref, file, "D2"))
	assert.Equal(t, want, f.filings())
	f.cmd("file", ref, file, "D1")
	assert.Equal(t, append(want, filingOf(filed2, featEntry(), miscRef)...), f.filings())
}

func TestFileCreatesTaskAgainAfterItsDeletion(t *testing.T) {
	t.Parallel()

	f, file := newReport(t)
	f.cmd("file", ref, file, "D1")
	f.aven(filed1, &stubTask{Deleted: true})
	assert.Contains(t, f.cmd("file", ref, file, "D1"), "FILED APP-N002 for D1")
}

// A run can continue from a state file that the Python version of the
// program wrote, so each key is the one that Python computes.
func TestEntryKeyMatchesPython(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		entry newTask
		want  string
	}{
		"characters that JSON encoders escape in different ways": {
			entry: newTask{
				Title: "<a> & b", Type: "fix", Description: "A \u2026 \U0001f600\n\"q\"\\ \t\u2028",
			},
			want: "7651a34178c6b86b",
		},
		"the delete character": {
			entry: newTask{Title: "\x7f", Type: "fix", Description: "d"},
			want:  "ca3b606e9c4e6d9c",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := tc.entry.key()
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestFileRefusalsFileNothing(t *testing.T) {
	t.Parallel()

	const (
		wrongID = "give D1 for the first entry"
		notOpen = "is not an open epic"
	)

	tests := map[string]struct {
		// by is the ref of the command. The default is ref.
		by string

		// args follow the file of the result.
		args []string
		want string
	}{
		"an entry past the end":      {args: []string{"D1", "D3"}, want: "its defects list has the length 2"},
		"an entry of an empty list":  {args: []string{"F1"}, want: "its followups list has the length 0"},
		"the entry 0":                {args: []string{"D0"}, want: wrongID},
		"a bare number":              {args: []string{"1"}, want: wrongID},
		"no entry":                   {want: "ENTRY"},
		"a task as the epic":         {args: []string{"D1", "--epic", queued1}, want: notOpen},
		"a closed epic":              {args: []string{"D1", "--epic", queued2}, want: notOpen},
		"a deleted epic":             {args: []string{"D1", "--epic", queued3}, want: notOpen},
		"an epic of another project": {args: []string{"D1", "--epic", queued4}, want: "belongs to the project x"},
		"an unknown epic":            {args: []string{"D1", "--epic", "NOPE-0001"}, want: "unknown-ref"},
		"the result of another task": {by: queued1, args: []string{"D1"}, want: "does not hold the result of a launch"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, file := newReport(t)
			f.aven(queued2, &stubTask{IsEpic: true, Status: statusDone})
			f.aven(queued3, &stubTask{IsEpic: true, Deleted: true})
			f.aven(queued4, &stubTask{IsEpic: true, Project: "x"})

			by := tc.by
			if by == "" {
				by = ref
			}

			assert.Contains(t, f.refused(append([]string{"file", by, file}, tc.args...)...), tc.want)
			assert.Empty(t, f.filings())
			assert.False(t, has(filepath.Join(f.run, runNotes)))
		})
	}
}

func TestFileNeedsOpenMiscellaneousEpic(t *testing.T) {
	t.Parallel()

	const add = "`aven add --project app Miscellaneous --epic`"

	tests := map[string]struct {
		// epic replaces the Miscellaneous epic.
		epic *stubTask

		// want is the command that the error gives.
		want string
	}{
		"another epic":   {epic: &stubTask{Title: "Other", IsEpic: true}, want: add},
		"a deleted epic": {epic: &stubTask{Title: miscEpic, IsEpic: true, Deleted: true}, want: add},
		"a closed epic": {
			epic: &stubTask{Title: miscEpic, IsEpic: true, Status: statusDone},
			want: "`aven edit APP-0100 --status inbox`",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, file := newReport(t)
			f.aven(miscRef, tc.epic)
			assert.Contains(t, f.refused("file", ref, file, "D1"), tc.want)
			assert.Equal(t, [][]string{{"list", "--epics", "--json", "--project", "app"}}, f.ran("list"))
			assert.Empty(t, f.filings())
		})
	}
}
