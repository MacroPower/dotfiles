package closer

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// untriaged runs the untriaged command and returns its rows.
func (f *fixture) untriaged(filters ...string) []untriagedRow {
	f.t.Helper()

	var rows []untriagedRow

	out := f.cmd(append([]string{"untriaged"}, filters...)...)
	require.NoError(f.t, json.Unmarshal([]byte(out), &rows), out)
	require.NotNil(f.t, rows, out)

	return rows
}

func TestTriageAddsOpenBlockers(t *testing.T) {
	t.Parallel()

	const (
		open = "APP-0001"
		done = "APP-0002"
		more = "APP-0003"
	)

	tests := map[string]struct {
		after   []string
		depends []string
		want    []string
	}{
		"no blocker":                     {want: []string{}},
		"two open blockers":              {depends: []string{more, open}, want: []string{more, open}},
		"a blocker that is done":         {depends: []string{done}, want: []string{}},
		"an open blocker and a done one": {depends: []string{open, done}, want: []string{open}},
		"an order that only the row names": {
			after:   []string{more},
			depends: []string{open},
			want:    []string{more, open},
		},
		"a blocker that the row names": {after: []string{open}, depends: []string{open}, want: []string{open}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.init()
			f.aven(done, &stubTask{Status: statusDone})
			f.aven(ref, &stubTask{DependsOn: tc.depends})
			f.triage(map[string]any{"ref": ref, "after": tc.after})
			assert.Equal(t, tc.want, f.task(ref).After)
		})
	}
}

func TestLaterTriageReadsBlockersAgain(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	f.aven(ref, &stubTask{DependsOn: []string{"APP-0001"}})
	f.triage(row(ref))
	assert.Equal(t, []string{"APP-0001"}, f.task(ref).After)

	f.aven("APP-0001", &stubTask{Status: statusDone})
	f.aven(ref, &stubTask{DependsOn: []string{"APP-0001", otherRef}})
	f.triage(row(ref))
	assert.Equal(t, []string{otherRef}, f.task(ref).After)
}

func TestNextWaitsForBlockerOfAven(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	f.aven("APP-0001", &stubTask{DependsOn: []string{otherRef}})
	f.triage(row("APP-0001"), row(otherRef))
	assert.Equal(t, []string{otherRef}, f.next())

	f.edit(func(st *state) { st.Tasks[otherRef].State = stateLanded })
	assert.Equal(t, []string{"APP-0001"}, f.next())
}

func TestNextStartsNoTaskBesideLastTask(t *testing.T) {
	t.Parallel()

	const lateLast = "APP-0001"

	// The run gains otherRef and lateLast after ref started. ref is marked
	// last, and want holds what starts while ref has the state.
	tests := map[string]struct {
		state string
		want  []string
	}{
		"inflight": {state: stateInflight, want: []string{}},
		"approved": {state: stateApproved, want: []string{}},
		"proposed": {state: stateProposed, want: []string{}},
		"landed":   {state: stateLanded, want: []string{otherRef}},
		"closed":   {state: stateClosed, want: []string{otherRef}},
		"noted":    {state: stateNoted, want: []string{otherRef}},
		"pending":  {state: statePending, want: []string{otherRef}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.init()
			f.triage(map[string]any{"ref": ref, "last": true})
			assert.Equal(t, []string{ref}, f.next())

			f.triage(row(otherRef), map[string]any{"ref": lateLast, "last": true})
			f.edit(func(st *state) { st.Tasks[ref].State = tc.state })
			assert.Equal(t, tc.want, f.next())
		})
	}
}

func TestNextStartsOneLastTask(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	f.triage(map[string]any{"ref": ref, "last": true}, map[string]any{"ref": otherRef, "last": true})

	started := f.next()
	assert.Len(t, started, 1)
	assert.Empty(t, f.next())

	f.edit(func(st *state) { st.Tasks[started[0]].State = stateLanded })
	assert.Len(t, f.next(), 1)
}

func TestTriageRefusesCycle(t *testing.T) {
	t.Parallel()

	const (
		a = "APP-0001"
		b = "APP-0002"
		c = "APP-0003"
	)

	after := func(ref string, blockers ...string) map[string]any {
		return map[string]any{"ref": ref, "after": blockers}
	}

	last := func(ref string, blockers ...string) map[string]any {
		return map[string]any{"ref": ref, "after": blockers, "last": true}
	}

	tests := map[string]struct {
		// depends maps a task to the blockers that aven records.
		depends map[string][]string

		// states holds the state of each held task that is not pending.
		states map[string]string

		held []map[string]any
		rows []map[string]any

		// want holds the lines that name a cycle. The triage loads the rows
		// when it is empty.
		want []string
	}{
		"two rows that name each other": {
			rows: []map[string]any{after(a, b), after(b, a)},
			want: []string{"APP-0001 waits for APP-0002, which waits for APP-0001"},
		},
		"three rows": {
			rows: []map[string]any{after(a, b), after(b, c), after(c, a)},
			want: []string{"APP-0001 waits for APP-0002, which waits for APP-0003, which waits for APP-0001"},
		},
		"a row that names its own task": {
			rows: []map[string]any{after(a, a), row(b)}, want: []string{"APP-0001 waits for APP-0001"},
		},
		"two cycles": {
			rows: []map[string]any{after(a, b), after(b, a), after(c, c)},
			want: []string{
				"APP-0001 waits for APP-0002, which waits for APP-0001", "APP-0003 waits for APP-0003",
			},
		},
		"a row and a task of the run": {
			held: []map[string]any{after(a, b)},
			rows: []map[string]any{after(b, a)},
			want: []string{"APP-0002 waits for APP-0001, which waits for APP-0002"},
		},
		"a row and a dependency of aven": {
			depends: map[string][]string{b: {a}},
			rows:    []map[string]any{after(a, b), row(b)},
			want:    []string{"APP-0001 waits for APP-0002, which waits for APP-0001"},
		},
		"a task that comes after a last task": {
			rows: []map[string]any{last(a), after(b, a)},
			want: []string{"APP-0001 waits for APP-0002, which waits for APP-0001"},
		},
		"a row after a last task of the run": {
			held: []map[string]any{last(a), row(c)},
			rows: []map[string]any{after(b, a)},
			want: []string{"APP-0002 waits for APP-0001, which waits for APP-0002"},
		},
		"a dependency of aven on a last task": {
			depends: map[string][]string{b: {a}},
			rows:    []map[string]any{last(a), row(b)},
			want:    []string{"APP-0001 waits for APP-0002, which waits for APP-0001"},
		},
		"a last task and a chain that leads to it": {
			rows: []map[string]any{after(c, b), after(b, a), last(a)},
			want: []string{
				"APP-0003 waits for APP-0002, which waits for APP-0001, which waits for APP-0003",
			},
		},
		"a last task and another task that name each other": {
			rows: []map[string]any{last(a, b), after(b, a)},
			want: []string{"APP-0001 waits for APP-0002, which waits for APP-0001"},
		},
		"a last task that comes after a last task": {
			rows: []map[string]any{last(a), last(b, a), row(c)},
		},
		"a last task that comes after another task": {
			rows: []map[string]any{last(a, b), row(b)},
		},
		"a chain without a cycle": {rows: []map[string]any{after(a, b, c), after(b, c), row(c)}},
		"a task of the run that started": {
			held:   []map[string]any{after(a, b)},
			states: map[string]string{a: stateInflight},
			rows:   []map[string]any{after(b, a)},
		},
		"a task of the run that landed": {
			held:   []map[string]any{after(a, b)},
			states: map[string]string{a: stateLanded},
			rows:   []map[string]any{after(b, a)},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.init()

			for ref, blockers := range tc.depends {
				f.aven(ref, &stubTask{DependsOn: blockers})
			}

			f.triage(tc.held...)
			f.edit(func(st *state) {
				for ref, held := range tc.states {
					st.Tasks[ref].State = held
				}
			})

			if tc.want == nil {
				f.triage(tc.rows...)

				return
			}

			before := f.read(f.run, stateFile)
			message := f.refused("triage", f.rows(tc.rows...))
			assert.Contains(
				t, message, "the triage loads no task:\n"+strings.Join(tc.want, "\n")+"\nThe tasks of each line wait",
			)
			assert.Equal(t, before, f.read(f.run, stateFile))
		})
	}
}

func TestTriageRepairsHeldCycle(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	f.triage(row(ref), row(otherRef))
	f.edit(func(st *state) {
		st.Tasks[ref].After = []string{otherRef}
		st.Tasks[otherRef].After = []string{ref}
	})

	// These rows do not close the cycle, although one of them waits for it.
	f.triage(row("APP-0001"), map[string]any{"ref": "APP-0003", "after": []string{ref}})
	assert.Equal(t, []string{"APP-0001"}, f.next())

	f.triage(row(ref))
	assert.Equal(t, []string{ref}, f.next())
}

func TestTriageLoadsNoRowWhenAvenFails(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	f.triage(row(ref))

	before := f.read(f.run, stateFile)
	file := f.rows(map[string]any{"ref": ref, "title": "new"}, row("NOPE-0000"))
	assert.Contains(t, f.refused("triage", file), "unknown-ref input=NOPE-0000")
	assert.Equal(t, before, f.read(f.run, stateFile))
}

func TestTriageRefusesRowWithoutField(t *testing.T) {
	t.Parallel()

	const (
		noRef   = "the row holds no ref"
		noTitle = "the row holds no title"
		noFiles = "the row holds no files list"
	)

	f := newFixture(t)
	f.init()
	f.triage(map[string]any{"ref": ref, "title": "held", "files": []string{"a.go"}})

	files := []string{"b.go"}
	valid := map[string]any{"ref": otherRef, "title": "t", "files": files}

	tests := map[string]struct {
		rows any
		want []string
	}{
		"no files list": {
			rows: []any{map[string]any{"ref": otherRef, "title": "t"}}, want: []string{otherRef + ": " + noFiles},
		},
		"no files list for a task of the run": {
			rows: []any{map[string]any{"ref": ref, "title": "t"}}, want: []string{ref + ": " + noFiles},
		},
		"a misspelled files key": {
			rows: []any{map[string]any{"ref": ref, "title": "t", "file": files}}, want: []string{ref + ": " + noFiles},
		},
		"null for the files": {
			rows: []any{map[string]any{"ref": ref, "title": "t", "files": nil}}, want: []string{ref + ": " + noFiles},
		},
		"null for a file": {
			rows: []any{map[string]any{"ref": ref, "title": "t", "files": []any{nil}}},
			want: []string{ref + ": " + noFiles},
		},
		"no title": {
			rows: []any{map[string]any{"ref": ref, "files": files}}, want: []string{ref + ": " + noTitle},
		},
		"no ref": {
			rows: []any{valid, map[string]any{"title": "t", "files": files}}, want: []string{"row 2: " + noRef},
		},
		"a null row": {rows: []any{valid, nil}, want: []string{"row 2: the row is null"}},
		"two rows": {
			rows: []any{map[string]any{"ref": ref, "title": "t"}, map[string]any{"ref": otherRef, "files": files}},
			want: []string{ref + ": " + noFiles, otherRef + ": " + noTitle},
		},
		"null for the list": {want: []string{"The file holds no list of rows"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := f.forTest(t)
			before := f.read(f.run, stateFile)

			message := f.refused("triage", f.encode(tc.rows, t.TempDir(), "rows.json"))
			assert.Contains(t, message, "the triage loads no task")

			for _, want := range tc.want {
				assert.Contains(t, message, want)
			}

			assert.Equal(t, before, f.read(f.run, stateFile))
		})
	}
}

func TestUntriagedPrintsOpenTasksOutsideRun(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	assert.Equal(t, []untriagedRow{}, f.untriaged())

	held := map[string]string{}

	for n, state := range states {
		ref := fmt.Sprintf("APP-000%d", n)
		held[ref] = state
		f.aven(ref, &stubTask{})
	}

	f.setTasks(held)
	f.aven("APP-0010", &stubTask{IsEpic: true})
	f.aven("APP-0011", &stubTask{Deleted: true})
	f.aven("APP-0012", &stubTask{Status: statusDone})
	f.aven("APP-0013", &stubTask{Status: "canceled"})
	assert.Equal(t, []untriagedRow{}, f.untriaged())

	want := []untriagedRow{}

	for n, status := range openStatuses {
		row := untriagedRow{Ref: fmt.Sprintf("APP-002%d", n), Title: "The task " + status, Priority: "high"}

		// The default filter leaves out the backlog.
		if status != statusBacklog {
			want = append(want, row)
		}

		f.aven(row.Ref, &stubTask{Title: row.Title, Priority: row.Priority, Status: status})
	}

	assert.Equal(t, want, f.untriaged())
}

func TestUntriagedKeepsCharactersOfTitle(t *testing.T) {
	t.Parallel()

	const title = "Print <a> & <b> \u2192 t\u00ebst"

	f := newFixture(t)
	f.init()
	f.aven(ref, &stubTask{Title: title})
	assert.Contains(t, f.cmd("untriaged"), `"title": "`+title+`"`)
}

func TestTriageTakesUntriagedRows(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	f.aven(ref, &stubTask{Title: "A new task", Priority: "high"})

	var rows []map[string]any

	require.NoError(t, json.Unmarshal([]byte(f.cmd("untriaged")), &rows))
	require.Len(t, rows, 1)

	rows[0]["files"] = []string{"a.go"}
	f.cmd("triage", f.encode(rows, f.tmp, "rows.json"))

	held := f.task(ref)
	assert.Equal(t, "A new task", held.Title)
	assert.Equal(t, "high", held.Priority)
	assert.Equal(t, []string{"a.go"}, held.Files)
	assert.Equal(t, statePending, held.State)
	assert.Empty(t, f.untriaged())
}

func TestUntriagedPassesFiltersToAven(t *testing.T) {
	t.Parallel()

	// aven refuses --open beside some filters, and the command applies the
	// limit itself.
	tests := map[string]struct{ filters, want string }{
		"no filter": {want: "--open"},
		"a project and a metadata key": {
			filters: "--project app --has-metadata review", want: "--open --project app --has-metadata review",
		},
		"a filter with an equals sign": {
			filters: "--metadata review=pending", want: "--open --metadata review=pending",
		},
		"deleted tasks too": {filters: "--project app --all", want: "--project app --all"},
		"deleted tasks too with a joined project": {
			filters: "--project=app --all", want: "--project=app --all",
		},
		"only deleted tasks":            {filters: "--deleted", want: "--deleted"},
		"tasks that start later":        {filters: "--upcoming", want: "--upcoming"},
		"open tasks":                    {filters: "--project app --open", want: "--project app --open"},
		"a limit":                       {filters: "--project app --limit 3", want: "--open --project app"},
		"a limit with its value joined": {filters: "--limit=3 --project app", want: "--open --project app"},
		"a limit and deleted tasks too": {filters: "--all --limit 3", want: "--all"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.init()
			f.untriaged(strings.Fields(tc.filters)...)
			assert.Equal(t, [][]string{append([]string{"list", "--json"}, strings.Fields(tc.want)...)}, f.ran("list"))
		})
	}
}

func TestUntriagedLimitCountsPrintedRows(t *testing.T) {
	t.Parallel()

	// aven lists three tasks that the command drops before the other tasks.
	f := newFixture(t)
	f.init()
	f.setTasks(map[string]string{"APP-0001": statePending})
	f.aven("APP-0001", &stubTask{})
	f.aven("APP-0002", &stubTask{IsEpic: true})
	f.aven("APP-0003", &stubTask{Status: statusDone})

	all := []string{"APP-0004", "APP-0005", "APP-0006"}
	for _, ref := range all {
		f.aven(ref, &stubTask{})
	}

	for filters, want := range map[string]int{
		"": 3, "--limit 2": 2, "--limit=2": 2, "--project app --limit 1": 1, "--limit 9": 3,
	} {
		refs := []string{}
		for _, row := range f.untriaged(strings.Fields(filters)...) {
			refs = append(refs, row.Ref)
		}

		assert.Equal(t, all[:want], refs, filters)
	}
}

func TestUntriagedRefusesLimitThatIsNoCount(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()

	for _, filters := range []string{
		"--limit 0", "--limit=0", "--limit -1", "--limit some", "--project app --limit", "--limit --project app",
	} {
		message := f.refused(append([]string{"untriaged"}, strings.Fields(filters)...)...)
		assert.Contains(t, message, "--limit takes a whole number of at least 1", filters)
	}

	assert.Empty(t, f.ran("list"))
}

func TestOtherCommandsRefuseFilters(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	f.triage(row(ref))

	before := f.read(f.run, stateFile)

	for _, args := range [][]string{
		{"status"}, {"next"}, {"triage", f.rows(row(otherRef))}, {"set", ref, stateNoted, "--note", note},
	} {
		message := f.refused(append(args, "--project", "app")...)
		assert.Contains(t, message, "flag provided but not defined: -project", args[0])
		assert.Equal(t, before, f.read(f.run, stateFile), args[0])
	}
}
