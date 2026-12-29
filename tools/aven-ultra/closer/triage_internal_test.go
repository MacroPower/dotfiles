package closer

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assertWarns checks that a command warned only about the given shared
// globs. The rule for the globs follows the warnings.
func (f *fixture) assertWarns(out output, globs []string) {
	f.t.Helper()

	want := ""
	for _, glob := range globs {
		want += "warning: the shared glob " + glob + " matches no file of any task\n"
	}

	if want != "" {
		want += globRule + " To replace a glob, run config --unshared OLD --shared NEW.\n"
	}

	assert.Equal(f.t, want, out.stderr)
}

// untriaged runs the untriaged command and returns its rows.
func (f *fixture) untriaged(filters ...string) []untriagedRow {
	f.t.Helper()

	var rows []untriagedRow

	out := f.cmd(append([]string{"untriaged"}, filters...)...)
	require.NoError(f.t, json.Unmarshal([]byte(out), &rows), out)
	require.NotNil(f.t, rows, out)

	return rows
}

func TestSharedGlobMatchesSlashAndPath(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		glob string
		file string
		want bool
	}{
		"a leading slash and the root file":   {glob: "/README.md", file: "README.md", want: true},
		"a leading slash and a nested file":   {glob: "/README.md", file: "docs/README.md"},
		"a leading star and the root file":    {glob: "*/README.md", file: "README.md", want: true},
		"a leading star and a nested file":    {glob: "*/README.md", file: "docs/README.md", want: true},
		"a bare name and the root file":       {glob: "README.md", file: "README.md"},
		"a bare path and a nested file":       {glob: "docs/README.md", file: "docs/README.md"},
		"a dot matches only a dot":            {glob: "/a.go", file: "abgo"},
		"a question mark":                     {glob: "/?.go", file: "a.go", want: true},
		"a question mark is one character":    {glob: "/?.go", file: "ab.go"},
		"a set":                               {glob: "/[a-c].go", file: "b.go", want: true},
		"a set without the character":         {glob: "/[a-c].go", file: "d.go"},
		"a negated set":                       {glob: "/[!a-c].go", file: "d.go", want: true},
		"a negated set with the character":    {glob: "/[!a-c].go", file: "b.go"},
		"a bracket that does not close":       {glob: "/[a.go", file: "[a.go", want: true},
		"a character outside ASCII":           {glob: "/t\u00ebst/*", file: "t\u00ebst/x", want: true},
		"the case of a letter is not ignored": {glob: "/readme.md", file: "README.md"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			shared, err := compileGlobs([]string{tc.glob})
			require.NoError(t, err)
			assert.Equal(t, tc.want, shared.match(repoFile{path: tc.file}))
		})
	}
}

func TestTriageWarnsAboutUnmatchedGlobs(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		shared []string

		// earlier holds the file of a task of an earlier triage.
		earlier string

		// files holds one file per task. A task with an empty text has none.
		files []string
		want  []string
	}{
		"no --shared flag":         {files: []string{"pkg/a.go"}},
		"a default glob as a flag": {shared: []string{"*/tests/*"}, files: []string{"pkg/a.go"}},
		"one glob of two": {
			shared: []string{
				"README.md",
				"*/docs/*",
			},
			files: []string{"docs/a.md", "README.md"},
			want:  []string{"README.md"},
		},
		"two globs": {
			shared: []string{
				"README.md",
				"docs/*",
			},
			files: []string{"docs/a.md"},
			want:  []string{"README.md", "docs/*"},
		},
		"a task without a file": {
			shared: []string{"/README.md"},
			files:  []string{""},
			want:   []string{"/README.md"},
		},
		"a file of an earlier task": {
			shared:  []string{"/README.md"},
			earlier: "README.md",
			files:   []string{"pkg/a.go"},
		},
		"a run without a task": {shared: []string{"README.md"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			flags := []string{}
			for _, glob := range tc.shared {
				flags = append(flags, "--shared", glob)
			}

			f := newFixture(t)
			f.init(flags...)

			if tc.earlier != "" {
				f.triage(map[string]any{"ref": ref, "files": []string{tc.earlier}})
			}

			rows := []map[string]any{}
			for n, file := range tc.files {
				rows = append(rows, map[string]any{"ref": fmt.Sprintf("APP-000%d", n), "files": strings.Fields(file)})
			}

			f.assertWarns(f.triage(rows...), tc.want)
		})
	}
}

func TestConfigWarnsAboutUnmatchedGlobs(t *testing.T) {
	t.Parallel()

	// The shared glob of the run does not match any file of the task.
	tests := map[string]struct {
		flags []string
		want  []string
		empty bool
	}{
		"a glob that matches no file": {flags: []string{"--shared", "README.md"}, want: []string{"README.md"}},
		"a glob that matches a file":  {flags: []string{"--shared", "/README.md"}},
		"a glob of init":              {flags: []string{"--shared", toolGlob}, want: []string{toolGlob}},
		"a glob that --unshared removes": {
			flags: []string{"--shared", toolGlob, "--unshared", toolGlob},
		},
		"no --shared flag":     {flags: []string{"--limit", "3"}},
		"a run without a task": {flags: []string{"--shared", "README.md"}, empty: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.flaggedRun()

			if !tc.empty {
				f.triage(map[string]any{"ref": ref, "files": []string{"README.md"}})
			}

			out := f.call(append([]string{"config"}, tc.flags...)...)
			f.assertWarns(out, tc.want)
			assert.True(t, json.Valid([]byte(out.stdout)), out.stdout)
		})
	}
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
		want = append(want, row)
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
