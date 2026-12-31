package closer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
)

// The tasks and the epics of the tests of the queue filters.
const (
	queued1 = "APP-0001"
	queued2 = "APP-0002"
	queued3 = "APP-0003"
	queued4 = "APP-0004"
	queued5 = "APP-0005"
	epic1   = "APP-0101"
	epic2   = "APP-0102"

	// skipLabel is a label that the filters of a test leave out.
	skipLabel = "self-improve"

	// noBug is the reason of the filter --label bug for a task without the
	// label.
	noBug = "it carries no label bug"
)

// newQueue returns a fixture whose aven knows the labels and the epics of
// the tests of the queue filters. It does not hold a run.
func newQueue(t *testing.T) *fixture {
	t.Helper()

	f := newFixture(t)
	f.labels("bug", "docs", skipLabel, "good first")
	f.aven(epic1, &stubTask{IsEpic: true})
	f.aven(epic2, &stubTask{IsEpic: true})

	return f
}

// initFilters starts a run with the filters of the flags and without the
// default status filter.
func (f *fixture) initFilters(flags ...string) {
	f.t.Helper()
	f.init(flags...)

	if !slices.Contains(flags, "--status") && !slices.Contains(flags, "--skip-status") {
		f.cmd("config", "--any-status")
	}
}

// shownRefs returns the ref of each task that aven showed.
func (f *fixture) shownRefs() []string {
	f.t.Helper()

	refs := []string{}
	for _, args := range f.ran("show") {
		refs = append(refs, args[1])
	}

	return refs
}

// untriagedRefs returns the refs that the untriaged command prints.
func (f *fixture) untriagedRefs(filters ...string) []string {
	f.t.Helper()

	var rows []untriagedRow

	require.NoError(f.t, json.Unmarshal([]byte(f.cmd(append([]string{"untriaged"}, filters...)...)), &rows))

	refs := []string{}
	for _, one := range rows {
		refs = append(refs, one.Ref)
	}

	return refs
}

// triageRefs triages one row per ref and requires that the command passes.
func (f *fixture) triageRefs(refs ...string) {
	f.t.Helper()
	f.call("triage", f.refRows(refs))
}

func (f *fixture) refRows(refs []string) string {
	f.t.Helper()

	rows := make([]map[string]any, 0, len(refs))
	for _, ref := range refs {
		rows = append(rows, row(ref))
	}

	return f.rows(rows...)
}

// assertTriageRefuses checks that the triage of the refs changes nothing and
// gives one line per refused task. held is the text about the refused tasks
// that the run holds.
func (f *fixture) assertTriageRefuses(refs []string, filters string, want []string, held string) {
	f.t.Helper()

	before := f.read(f.run, stateFile)
	message := f.refused("triage", f.refRows(refs))

	assert.Equal(f.t, "aven-ultra: the triage refuses "+counted(len(want), "task")+" of the list because of the queue"+
		" filters of the run, "+filters+", so it loads no task:\n"+strings.Join(want, "\n")+
		"\nRemove the rows of those tasks, or change the filters with config"+held+"\n", message)
	assert.Equal(f.t, before, f.read(f.run, stateFile))
}

func TestInitRecordsFilters(t *testing.T) {
	t.Parallel()

	// skipBacklog is the default of the status dimension.
	const skipBacklog = "--skip-status backlog"

	tests := map[string]struct {
		// flags holds one flag and its value per entry.
		flags [][2]string

		// want is what the status command prints.
		want string
	}{
		"no filter": {want: skipBacklog},
		"several statuses": {
			flags: [][2]string{{"--status", "todo"}, {"--status", "inbox"}},
			want:  "--status todo --status inbox",
		},
		"a skipped status": {
			flags: [][2]string{{"--skip-status", "backlog"}},
			want:  "--skip-status backlog",
		},
		"several priorities and a skipped priority": {
			flags: [][2]string{{"--priority", "high"}, {"--priority", "urgent"}, {"--skip-priority", "high"}},
			want:  skipBacklog + " --priority high --priority urgent --skip-priority high",
		},
		"the last lowest priority applies": {
			flags: [][2]string{{"--min-priority", "low"}, {"--min-priority", "high"}},
			want:  skipBacklog + " --min-priority high",
		},
		// A task that carries docs and not bug passes.
		"a label that another label flag skips": {
			flags: [][2]string{{"--label", "bug"}, {"--label", "docs"}, {"--skip-label", "bug"}},
			want:  skipBacklog + " --label bug --label docs --skip-label bug",
		},
		"a repeated value": {
			flags: [][2]string{{"--label", "bug"}, {"--label", "bug"}},
			want:  skipBacklog + " --label bug",
		},
		"a label with a space": {
			flags: [][2]string{{"--label", "good first"}},
			want:  skipBacklog + " --label 'good first'",
		},
		"several epics": {
			flags: [][2]string{{"--epic", epic1}, {"--epic", epic2}},
			want:  skipBacklog + " --epic APP-0101 --epic APP-0102",
		},
		"a skipped epic": {
			flags: [][2]string{{"--skip-epic", epic1}},
			want:  skipBacklog + " --skip-epic APP-0101",
		},
		"every dimension in the order of the status command": {
			flags: [][2]string{
				{"--epic", epic1}, {"--skip-label", skipLabel}, {"--min-priority", "low"}, {"--status", "todo"},
			},
			want: "--status todo --min-priority low --skip-label self-improve --epic APP-0101",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			flags := []string{}
			for _, flag := range tc.flags {
				flags = append(flags, flag[:]...)
			}

			f := newQueue(t)
			f.init(flags...)
			assert.Equal(t, []string{tc.want}, f.status("filters"))
		})
	}
}

func TestConfigReplacesFiltersOfEachNamedDimension(t *testing.T) {
	t.Parallel()

	const (
		status   = `"status": {"only": ["todo"]}`
		priority = `"priority": {"min": "low"}`
		label    = `"label": {"only": ["bug"], "skip": ["docs"]}`
	)

	tests := map[string]struct {
		flags []string

		// want is the JSON text of the filters.
		want string
	}{
		"no filter flag": {want: status + "," + priority + "," + label},
		"a status flag": {
			flags: []string{"--status", "inbox", "--status", "active"},
			want:  `"status": {"only": ["inbox", "active"]},` + priority + "," + label,
		},
		"a skipped label replaces every label filter": {
			flags: []string{"--skip-label", skipLabel},
			want:  status + "," + priority + `, "label": {"skip": ["self-improve"]}`,
		},
		"--any-status":   {flags: []string{"--any-status"}, want: priority + "," + label},
		"--any-priority": {flags: []string{"--any-priority"}, want: status + "," + label},
		"--any-label":    {flags: []string{"--any-label"}, want: status + "," + priority},
		"two dimensions": {
			flags: []string{"--priority", "high", "--any-label"},
			want:  status + `, "priority": {"only": ["high"]}`,
		},
		"every --any flag": {flags: []string{"--any-status", "--any-priority", "--any-label", "--any-epic"}},
		"an epic flag": {
			flags: []string{"--epic", epic1},
			want:  status + "," + priority + "," + label + `, "epic": {"only": ["APP-0101"]}`,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newQueue(t)
			f.init("--status", "todo", "--min-priority", "low", "--label", "bug", "--skip-label", "docs")

			type filters struct {
				Filters json.RawMessage `json:"filters"`
			}

			var (
				printed filters
				saved   struct {
					Config filters `json:"config"`
				}
			)

			require.NoError(t, json.Unmarshal([]byte(f.cmd(append([]string{"config"}, tc.flags...)...)), &printed))
			f.decode(&saved, f.run, stateFile)
			assert.JSONEq(t, "{"+tc.want+"}", string(printed.Filters))
			assert.JSONEq(t, "{"+tc.want+"}", string(saved.Config.Filters))
		})
	}
}

func TestRefusesFiltersThatLetNoTaskIn(t *testing.T) {
	t.Parallel()

	const noTask = "let no task into the queue"

	tests := map[string]struct {
		flags []string
		want  string
	}{
		"a closed status": {
			flags: []string{"--status", "done"},
			want:  `"done"`,
		},
		"a skipped closed status": {
			flags: []string{"--skip-status", "canceled"},
			want:  `"canceled"`,
		},
		"an unknown priority": {
			flags: []string{"--priority", "critical"},
			want:  "none, low, medium, high, urgent",
		},
		"an unknown lowest priority": {
			flags: []string{"--min-priority", "critical"},
			want:  "none, low, medium, high, urgent",
		},
		"an empty label": {
			flags: []string{"--label", ""},
			want:  "give the name of a label",
		},
		"an unknown label": {
			flags: []string{"--label", "bug", "--label", "bgu"},
			want:  "aven knows no label bgu. The labels of aven are bug docs self-improve good first",
		},
		"an unknown skipped label": {
			flags: []string{"--skip-label", "slef-improve"},
			want:  "aven knows no label slef-improve.",
		},
		"a status that the run skips": {
			flags: []string{"--status", "todo", "--skip-status", "todo"},
			want:  "the status filters --status todo --skip-status todo " + noTask,
		},
		"every status skipped": {
			flags: []string{
				"--skip-status=inbox", "--skip-status=backlog", "--skip-status=todo", "--skip-status=active",
			},
			want: noTask,
		},
		"a priority lower than the lowest priority": {
			flags: []string{"--priority", "low", "--min-priority", "high"},
			want:  "the priority filters --priority low --min-priority high " + noTask,
		},
		"every priority skipped": {
			flags: []string{
				"--skip-priority=none", "--skip-priority=low", "--skip-priority=medium", "--skip-priority=high",
				"--skip-priority=urgent",
			},
			want: noTask,
		},
		"a label that the run skips": {
			flags: []string{"--label", "bug", "--skip-label", "bug"},
			want:  "the label filters --label bug --skip-label bug " + noTask,
		},
		"an empty epic": {
			flags: []string{"--epic", ""},
			want:  "give the ref of an epic",
		},
		"an unknown epic": {
			flags: []string{"--epic", "NOPE-0001"},
			want:  "unknown-ref",
		},
		"a task that is not an epic": {
			flags: []string{"--epic", queued1},
			want:  "APP-0001 is not an epic.",
		},
		"a skipped task that is not an epic": {
			flags: []string{"--skip-epic", queued1},
			want:  "APP-0001 is not an epic.",
		},
		"an epic that the run skips": {
			flags: []string{"--epic", epic1, "--skip-epic", epic1},
			want:  "the epic filters --epic APP-0101 --skip-epic APP-0101 " + noTask,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newQueue(t)
			assert.Contains(t, f.refused(append([]string{"init", "--run", f.run}, tc.flags...)...), tc.want)
			assert.False(t, has(f.run))

			f.init()

			before := f.read(f.run, stateFile)

			assert.Contains(t, f.refused(append([]string{"config"}, tc.flags...)...), tc.want)
			assert.Equal(t, before, f.read(f.run, stateFile))
		})
	}
}

func TestConfigRefusesAnyFlagBesideItsDimension(t *testing.T) {
	t.Parallel()

	tests := map[string][]string{
		dimStatus:   {"--any-status", "--status", "todo"},
		dimPriority: {"--min-priority", "low", "--any-priority"},
		dimLabel:    {"--any-label", "--skip-label", "bug"},
		dimEpic:     {"--any-epic", "--epic", epic1},
	}
	for dim, flags := range tests {
		t.Run(dim, func(t *testing.T) {
			t.Parallel()

			f := newQueue(t)
			f.init("--label", "docs")

			before := f.read(f.run, stateFile)

			assert.Contains(
				t, f.refused(append([]string{"config"}, flags...)...), "--any-"+dim+" removes the "+dim+" filters",
			)
			assert.Equal(t, before, f.read(f.run, stateFile))
		})
	}
}

func TestOnlyLabelFlagsAskAvenForLabels(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init("--status", "todo")
	f.cmd("config", "--any-label", "--limit", "3")
	assert.Empty(t, f.ran("label"))
	assert.Contains(t, f.refused("config", "--label", "bug"), "aven knows no label bug. The labels of aven are none")
}

func TestEpicFlagsRecordTheRefThatAvenPrints(t *testing.T) {
	t.Parallel()

	f := newQueue(t)
	f.initFilters()

	// aven takes a ref without its prefix, and it prints the full ref. The
	// stub prints the ref that it gets, so this script takes its place.
	file := f.write("#!/bin/sh\necho '{\"ref\": \"APP-0101\", \"is_epic\": true}'\n", f.tmp, "epic-bin", "aven")
	require.NoError(t, os.Chmod(file, 0o755))

	f.env["PATH"] = strings.Join(
		[]string{filepath.Dir(file), filepath.Join(f.tmp, "bin"), systemPath}, string(os.PathListSeparator),
	)

	f.cmd("config", "--epic", epic1, "--epic", "0101")
	assert.Equal(t, []string{"--epic APP-0101"}, f.status("filters"))
}

func TestUntriagedAppliesFilters(t *testing.T) {
	t.Parallel()

	listed := map[string]*stubTask{
		queued1: {Status: "inbox", Priority: "none"},
		queued2: {Status: "backlog", Priority: "low", Labels: []string{"docs"}},
		queued3: {Status: "todo", Priority: "medium", Labels: []string{"bug"}, Epic: epic1},
		queued4: {Status: "active", Priority: "high", Labels: []string{"bug", skipLabel}, Epic: epic2},
		queued5: {Status: "todo", Priority: "urgent", Labels: []string{skipLabel}},
	}

	tests := map[string]struct {
		flags []string
		want  []string
	}{
		"no filter": {want: []string{queued1, queued2, queued3, queued4, queued5}},
		"several statuses": {
			flags: []string{"--status", "todo", "--status", "inbox"},
			want:  []string{queued1, queued3, queued5},
		},
		"a skipped status": {
			flags: []string{"--skip-status", "backlog"},
			want:  []string{queued1, queued3, queued4, queued5},
		},
		"several priorities": {
			flags: []string{"--priority", "low", "--priority", "urgent"},
			want:  []string{queued2, queued5},
		},
		"a lowest priority": {flags: []string{"--min-priority", "medium"}, want: []string{queued3, queued4, queued5}},
		"the lowest priority none": {
			flags: []string{"--min-priority", "none"}, want: []string{queued1, queued2, queued3, queued4, queued5},
		},
		"a skipped priority": {
			flags: []string{"--skip-priority", "none"},
			want:  []string{queued2, queued3, queued4, queued5},
		},
		"several labels": {
			flags: []string{"--label", "bug", "--label", "docs"},
			want:  []string{queued2, queued3, queued4},
		},
		"a skipped label": {flags: []string{"--skip-label", skipLabel}, want: []string{queued1, queued2, queued3}},
		"a label and a skipped label": {
			flags: []string{"--label", "bug", "--skip-label", skipLabel}, want: []string{queued3},
		},
		"an epic":        {flags: []string{"--epic", epic1}, want: []string{queued3}},
		"several epics":  {flags: []string{"--epic", epic1, "--epic", epic2}, want: []string{queued3, queued4}},
		"a skipped epic": {flags: []string{"--skip-epic", epic1}, want: []string{queued1, queued2, queued4, queued5}},
		"an epic and a skipped label": {
			flags: []string{"--epic", epic2, "--skip-label", skipLabel}, want: []string{},
		},
		"several dimensions": {
			flags: []string{
				"--status", "todo", "--status", "active", "--min-priority", "medium", "--skip-label", skipLabel,
			},
			want: []string{queued3},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newQueue(t)
			f.initFilters(tc.flags...)

			for ref, one := range listed {
				f.aven(ref, one)
			}

			// The run config keeps the filters, so another session applies
			// them too.
			assert.Equal(t, tc.want, f.in("later").untriagedRefs("--project", "app"))

			// aven list does not get a filter of the run.
			assert.Equal(t, [][]string{{"list", "--json", "--open", "--project", "app"}}, f.ran("list"))
		})
	}
}

func TestUntriagedLimitCountsRowsThatFiltersLetIn(t *testing.T) {
	t.Parallel()

	f := newQueue(t)
	f.init("--skip-label", skipLabel)

	for _, ref := range []string{queued1, queued2, queued3, queued4, queued5} {
		f.aven(ref, &stubTask{})
	}

	f.aven(queued1, &stubTask{Labels: []string{skipLabel}})
	f.aven(queued3, &stubTask{Labels: []string{skipLabel}})
	assert.Equal(t, []string{queued2, queued4}, f.untriagedRefs("--limit", "2"))
}

func TestUntriagedRefusesFiltersOfQueueDimensions(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		filters []string

		// want holds the flags that the refusal names.
		want string
	}{
		"a status": {
			filters: []string{"--project", "app", "--status", "todo"},
			want:    "--status",
		},
		"a status with an attached value": {filters: []string{"--status=todo"}, want: "--status"},
		"a priority":                      {filters: []string{"--priority", "high"}, want: "--priority"},
		"a label with an attached value":  {filters: []string{"--project", "app", "--label=bug"}, want: "--label"},
		"a label and a priority": {
			filters: []string{"--label", "bug", "--priority", "high"}, want: "--label or --priority",
		},
		"an epic": {filters: []string{"--epic", epic1}, want: "--epic"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newQueue(t)
			f.init()

			message := f.refused(append([]string{"untriaged"}, tc.filters...)...)
			assert.Contains(t, message, "untriaged takes no "+tc.want+" filter")
			assert.Contains(t, message, "Set them with config")
			assert.Empty(t, f.ran("list"))
		})
	}
}

func TestTriageAppliesFilters(t *testing.T) {
	t.Parallel()

	const (
		limits = "--min-priority medium --skip-label self-improve"
		todo   = "--status todo"
	)

	// chained waits for queued2, which waits for queued3.
	chained := func(last *stubTask) map[string]*stubTask {
		return map[string]*stubTask{
			queued1: {DependsOn: []string{queued2}}, queued2: {DependsOn: []string{queued3}}, queued3: last,
		}
	}

	tests := map[string]struct {
		// filters holds the flags of init.
		filters string
		tasks   map[string]*stubTask

		// held names the tasks that the run holds before the triage.
		held []string
		refs []string

		// want holds the line of each refused task. It is empty when the
		// triage loads the list.
		want []string

		// asked names the tasks that the command asks aven to show. The
		// default is refs.
		asked []string
	}{
		"a task that passes": {
			filters: limits,
			tasks:   map[string]*stubTask{queued1: {Priority: "high", Labels: []string{"bug"}}},
			refs:    []string{queued1},
		},
		"a task with a skipped label": {
			filters: limits,
			tasks:   map[string]*stubTask{queued1: {Priority: "high", Labels: []string{skipLabel}}},
			refs:    []string{queued1},
			want:    []string{"APP-0001: the run skips the label self-improve"},
		},
		"a task that fails two filters": {
			filters: limits,
			tasks:   map[string]*stubTask{queued1: {Priority: "low", Labels: []string{"bug", skipLabel}}},
			refs:    []string{queued1},
			want: []string{
				"APP-0001: its priority low is lower than medium, and the run skips the label self-improve",
			},
		},
		"a list with one task that fails": {
			filters: limits,
			tasks:   map[string]*stubTask{queued1: {Priority: "high"}, queued2: {Priority: "low"}},
			refs:    []string{queued1, queued2},
			want:    []string{"APP-0002: its priority low is lower than medium"},
		},
		"one value of each filter": {
			filters: "--status todo --priority high --label bug",
			tasks:   map[string]*stubTask{queued1: {Status: "inbox", Priority: "low"}},
			refs:    []string{queued1},
			want: []string{
				"APP-0001: its status inbox is not todo, and its priority low is not high, and " + noBug,
			},
		},
		"two values of each filter": {
			filters: "--status todo --status active --priority high --priority urgent --label bug --label docs",
			tasks:   map[string]*stubTask{queued1: {Status: "backlog", Labels: []string{"good first"}}},
			refs:    []string{queued1},
			want: []string{
				"APP-0001: its status backlog is not todo or active, and its priority none is not high or urgent," +
					" and it carries no label bug or docs",
			},
		},
		"an epic and a task without one": {
			filters: "--epic APP-0101",
			refs:    []string{queued1},
			want:    []string{"APP-0001: it is not a child of the epic APP-0101"},
		},
		"two epics and a child of another epic": {
			filters: "--epic APP-0101 --epic APP-0102",
			tasks:   map[string]*stubTask{queued1: {Epic: "APP-0103"}},
			refs:    []string{queued1},
			want:    []string{"APP-0001: it is not a child of the epic APP-0101 or APP-0102"},
		},
		"a skipped epic": {
			filters: "--skip-epic APP-0101",
			tasks:   map[string]*stubTask{queued1: {Epic: epic1}},
			refs:    []string{queued1},
			want:    []string{"APP-0001: the run skips the epic APP-0101"},
		},

		// The next command waits only for the tasks that the run holds.
		"a blocker that the filters leave out": {
			filters: todo,
			tasks:   map[string]*stubTask{queued1: {DependsOn: []string{queued2}}, queued2: {Status: "inbox"}},
			refs:    []string{queued1},
			want:    []string{"APP-0001: it waits for APP-0002, which the queue filters leave out"},
			asked:   []string{queued1, queued2},
		},
		"a task and its blocker that the filters leave out": {
			filters: todo,
			tasks: map[string]*stubTask{
				queued1: {Status: "inbox", DependsOn: []string{queued2}}, queued2: {Status: "inbox"},
			},
			refs: []string{queued1},
			want: []string{
				"APP-0001: its status inbox is not todo, and it waits for APP-0002, which the queue filters leave out",
			},
			asked: []string{queued1, queued2},
		},
		"a blocker that the filters let in": {
			filters: todo,
			tasks:   map[string]*stubTask{queued1: {DependsOn: []string{queued2}}},
			refs:    []string{queued1},
			asked:   []string{queued1, queued2},
		},
		"a blocker that the list adds": {
			filters: todo,
			tasks:   map[string]*stubTask{queued1: {DependsOn: []string{queued2}}},
			refs:    []string{queued1, queued2},
		},
		"a blocker that the run holds": {
			filters: todo,
			tasks:   map[string]*stubTask{queued1: {DependsOn: []string{queued2}}, queued2: {Status: "active"}},
			held:    []string{queued2},
			refs:    []string{queued1},
		},

		// The triage refuses a blocker whose own blocker the filters leave
		// out, so that blocker never joins the run.
		"a blocker that waits for a task that the filters leave out": {
			filters: todo,
			tasks:   chained(&stubTask{Status: "inbox"}),
			refs:    []string{queued1},
			want: []string{
				"APP-0001: it waits for APP-0002, which waits for APP-0003, which the queue filters leave out",
			},
			asked: []string{queued1, queued2, queued3},
		},
		"a list that holds that blocker": {
			filters: todo,
			tasks:   chained(&stubTask{Status: "inbox"}),
			refs:    []string{queued1, queued2},
			want: []string{
				"APP-0001: it waits for APP-0002, which waits for APP-0003, which the queue filters leave out",
				"APP-0002: it waits for APP-0003, which the queue filters leave out",
			},
			asked: []string{queued1, queued2, queued3},
		},
		"a chain that the filters let in": {
			filters: todo,
			tasks:   chained(&stubTask{}),
			refs:    []string{queued1},
			asked:   []string{queued1, queued2, queued3},
		},
		"a chain that ends at a task that the run holds": {
			filters: todo,
			tasks:   chained(&stubTask{Status: "inbox"}),
			held:    []string{queued3},
			refs:    []string{queued1, queued2},
		},
		"a cycle of blockers": {
			filters: todo,
			tasks:   chained(&stubTask{DependsOn: []string{queued2}}),
			refs:    []string{queued1},
			asked:   []string{queued1, queued2, queued3},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newQueue(t)
			f.initFilters(strings.Fields(tc.filters)...)

			if tc.held != nil {
				f.triageRefs(tc.held...)
			}

			for ref, held := range tc.tasks {
				f.aven(ref, held)
			}

			before := len(f.shownRefs())

			if tc.want != nil {
				f.assertTriageRefuses(tc.refs, tc.filters, tc.want, "")
			} else {
				f.triageRefs(tc.refs...)
				assert.ElementsMatch(t, append(slices.Clone(tc.held), tc.refs...), f.state().refs(statePending))

				for _, ref := range tc.refs {
					after := []string{}
					if held := tc.tasks[ref]; held != nil {
						after = append(after, held.DependsOn...)
					}

					assert.Equal(t, after, f.task(ref).After)
				}
			}

			asked := tc.asked
			if asked == nil {
				asked = tc.refs
			}

			assert.Equal(t, asked, f.shownRefs()[before:])
		})
	}
}

func TestTriageRefusesHeldPendingTasks(t *testing.T) {
	t.Parallel()

	const (
		start = ". The run holds "
		end   = " to noted with set REF noted --note TEXT, unless config lets the blocker in"
	)

	tests := map[string]struct {
		tasks map[string]*stubTask

		// held names the tasks that the run holds and that the list updates.
		held []string
		want []string

		// text is the text about the held tasks.
		text string
	}{
		"a pending task": {
			tasks: map[string]*stubTask{queued1: {DependsOn: []string{queued2}}, queued2: {Status: "inbox"}},
			held:  []string{queued1},
			want:  []string{"APP-0001: it waits for APP-0002, which the queue filters leave out"},
			text:  start + "APP-0001, and next starts it before its blocker lands. So also set it" + end,
		},
		// The run keeps each task that it holds, so it does not judge
		// the task itself by the filters.
		"a pending task that the filters leave out": {
			tasks: map[string]*stubTask{
				queued1: {Status: "inbox", DependsOn: []string{queued2}}, queued2: {Status: "inbox"},
			},
			held: []string{queued1},
			want: []string{"APP-0001: it waits for APP-0002, which the queue filters leave out"},
			text: start + "APP-0001, and next starts it before its blocker lands. So also set it" + end,
		},
		"two pending tasks": {
			tasks: map[string]*stubTask{
				queued1: {DependsOn: []string{queued2}},
				queued2: {Status: "inbox"},
				queued3: {
					DependsOn: []string{queued4},
				},
				queued4: {DependsOn: []string{queued5}},
				queued5: {Status: "inbox"},
			},
			held: []string{queued1, queued3},
			want: []string{
				"APP-0001: it waits for APP-0002, which the queue filters leave out",
				"APP-0003: it waits for APP-0004, which waits for APP-0005, which the queue filters leave out",
			},
			text: start + "APP-0001 APP-0003, and next starts each of them before its blocker lands. So also set each of" +
				" them" + end,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// aven records the blockers after the tasks joined the run.
			f := newQueue(t)
			f.init("--status", "todo")
			f.triageRefs(tc.held...)

			for ref, held := range tc.tasks {
				f.aven(ref, held)
			}

			before := len(f.shownRefs())

			f.assertTriageRefuses(tc.held, "--status todo", tc.want, tc.text)

			for _, ref := range tc.held {
				assert.NotContains(t, f.shownRefs()[before:], ref)
				f.set(ref, stateNoted)
			}

			assert.Empty(t, f.next())
		})
	}
}

func TestTriageLoadsStartedTaskWithBlockerThatFiltersLeaveOut(t *testing.T) {
	t.Parallel()

	f := newQueue(t)
	f.running("--status", "todo")
	f.aven(ref, &stubTask{Status: "active", DependsOn: []string{queued2}})
	f.aven(queued2, &stubTask{Status: "inbox"})

	before := f.shownRefs()

	f.triageRefs(ref)
	assert.Equal(t, []string{queued2}, f.task(ref).After)
	assert.Equal(t, before, f.shownRefs())
}

func TestTriageKeepsTasksThatRunHolds(t *testing.T) {
	t.Parallel()

	f := newQueue(t)
	f.init("--min-priority", "medium")
	f.aven(ref, &stubTask{Priority: "high"})
	f.triageRefs(ref)

	before := f.shownRefs()

	f.aven(ref, &stubTask{Priority: "none"})
	f.cmd("config", "--min-priority", "urgent")
	f.triage(map[string]any{"ref": ref, "files": []string{"a.go"}})
	assert.Equal(t, []string{"a.go"}, f.task(ref).Files)
	assert.Equal(t, before, f.shownRefs())
}

// A run can continue from a state file that lacks the filters key. The
// commands then do not apply a queue filter.
func TestRunWithoutFilters(t *testing.T) {
	t.Parallel()

	for _, lacks := range []bool{false, true} {
		t.Run("lacks the key: "+strconv.FormatBool(lacks), func(t *testing.T) {
			t.Parallel()

			f := newQueue(t)
			f.initFilters()

			if lacks {
				f.dropKeys("config.filters")
			}

			assert.Equal(t, []string{"none"}, f.status("filters"))
			f.aven(queued2, &stubTask{Labels: []string{"bug"}, DependsOn: []string{queued3}})
			assert.Equal(t, []string{queued2}, f.untriagedRefs())
			f.triageRefs(queued2)
			assert.Equal(t, []string{queued2}, f.state().refs(statePending))
			assert.Empty(t, f.shownRefs())
			f.cmd("config", "--skip-label", "bug")
			assert.Equal(t, []string{"--skip-label bug"}, f.status("filters"))
		})
	}
}

// earlierSkillRun returns the sessions of an earlier run and of a new run,
// which have different versions of the skill. The earlier run has no queue
// filter. It started the tasks of started, and it holds one pending task per
// row.
func (f *fixture) earlierSkillRun(started []string, rows ...map[string]any) (*fixture, *fixture) {
	f.t.Helper()

	first, second := f.in("first"), f.in("second")
	second.run = filepath.Join(f.tmp, "second")

	first.initFilters()

	if len(started) > 0 {
		first.triageRefs(started...)
		require.Equal(f.t, started, first.next())
	}

	if len(rows) > 0 {
		first.triage(rows...)
	}

	f.changeSkill("SKILL.md")

	return first, second
}

// inPlaceOf starts the new run in place of the earlier run. It returns the
// output of init without its first line, which names the earlier run, and
// without its last line, which names the new run.
func (f *fixture) inPlaceOf(first *fixture, flags ...string) []string {
	f.t.Helper()

	printed := strings.Split(strings.TrimSuffix(f.init(flags...), "\n"), "\n")
	last := len(printed) - 1

	require.Equal(f.t, "replaced the run at "+first.run, printed[0])
	require.Contains(f.t, printed[last], "run="+f.run+" ")
	assert.Equal(f.t, []string{first.run}, f.state().Replaces)

	return printed[1:last]
}

func TestInitAppliesFiltersToPendingTasks(t *testing.T) {
	t.Parallel()

	const (
		moved1  = "moved 1 unfinished task of that run to the new run:"
		moved2  = "moved 2 unfinished tasks of that run to the new run:"
		waited1 = "moved 1 pending task that the queue filters leave out, because a moved task waits for it:"
		waited2 = "moved 2 pending tasks that the queue filters leave out, because moved tasks wait for them:"
		left1   = "left 1 pending task that the queue filters leave out in that run:"
		left2   = "left 2 pending tasks that the queue filters leave out in that run:"
		noted1  = "moved 1 noted task of that run to the new run:"
	)

	// The new run takes only tasks with the label bug.
	bug := func(after ...string) *stubTask { return &stubTask{Labels: []string{"bug"}, DependsOn: after} }
	docs := func(after ...string) *stubTask { return &stubTask{Labels: []string{"docs"}, DependsOn: after} }

	tests := map[string]struct {
		// started, rows, and noted hold the tasks of the earlier run.
		started []string
		rows    []map[string]any
		noted   []string

		// tasks holds the tasks of aven when the new run starts.
		tasks map[string]*stubTask

		// want holds the lines that init prints, and asked the tasks that it
		// asks aven to show.
		want  []string
		asked []string

		// moved holds the state of each task of the new run, and left holds
		// the pending tasks of the earlier run.
		moved map[string]string
		left  []string

		// starts names the tasks that next starts in the new run.
		starts []string
	}{
		"pending tasks that the filters leave out": {
			rows:  []map[string]any{row(queued1), row(queued2)},
			tasks: map[string]*stubTask{queued1: docs(), queued2: docs()},
			want:  []string{left2, "APP-0001: " + noBug, "APP-0002: " + noBug},
			asked: []string{queued1, queued2},
			left:  []string{queued1, queued2},
		},
		"started tasks and noted tasks move whatever the filters": {
			started: []string{queued1},
			rows:    []map[string]any{row(queued2), row(queued3), row(queued4)},
			noted:   []string{queued4},
			tasks:   map[string]*stubTask{queued1: docs(), queued2: docs(), queued3: bug(), queued4: docs()},
			want: []string{
				moved2, "APP-0001 (inflight) APP-0003 (pending)", noted1, queued4, left1, "APP-0002: " + noBug,
			},
			asked:  []string{queued2, queued3},
			moved:  map[string]string{queued1: stateInflight, queued3: statePending, queued4: stateNoted},
			left:   []string{queued2},
			starts: []string{queued3},
		},
		"a row orders the tasks": {
			rows:   []map[string]any{row(queued1), {"ref": queued3, "after": []string{queued1}}},
			tasks:  map[string]*stubTask{queued1: docs(), queued3: bug()},
			want:   []string{moved2, "APP-0001 (pending) APP-0003 (pending)", waited1, "APP-0001: " + noBug},
			asked:  []string{queued1, queued3},
			moved:  map[string]string{queued1: statePending, queued3: statePending},
			starts: []string{queued1},
		},
		// The after lists of the earlier run lack the blockers, because aven
		// recorded them after the triage.
		"aven records the blockers": {
			rows:  []map[string]any{row(queued1), row(queued2), row(queued3)},
			tasks: map[string]*stubTask{queued1: docs(), queued2: docs(queued1), queued3: bug(queued2)},
			want: []string{
				"moved 3 unfinished tasks of that run to the new run:",
				"APP-0001 (pending) APP-0002 (pending) APP-0003 (pending)",
				waited2, "APP-0001: " + noBug, "APP-0002: " + noBug,
			},
			asked:  []string{queued1, queued2, queued3},
			moved:  map[string]string{queued1: statePending, queued2: statePending, queued3: statePending},
			starts: []string{queued1},
		},
		"a noted task waits for a pending task": {
			rows:   []map[string]any{row(queued1), {"ref": queued3, "after": []string{queued1}}},
			noted:  []string{queued3},
			tasks:  map[string]*stubTask{queued1: docs(), queued3: bug()},
			want:   []string{moved1, "APP-0001 (pending)", noted1, queued3, waited1, "APP-0001: " + noBug},
			asked:  []string{queued1},
			moved:  map[string]string{queued1: statePending, queued3: stateNoted},
			starts: []string{queued1},
		},

		// The earlier run does not hold the blocker, and next waits only for
		// the tasks that the run holds.
		"a blocker that the filters leave out": {
			rows:  []map[string]any{row(queued1)},
			tasks: map[string]*stubTask{queued1: bug(queued2), queued2: docs()},
			want:  []string{left1, "APP-0001: it waits for APP-0002, which the queue filters leave out"},
			asked: []string{queued1, queued2},
			left:  []string{queued1},
		},
		"a task and its blocker that the filters leave out": {
			rows:  []map[string]any{row(queued1)},
			tasks: map[string]*stubTask{queued1: docs(queued2), queued2: docs()},
			want: []string{
				left1, "APP-0001: " + noBug + ", and it waits for APP-0002, which the queue filters leave out",
			},
			asked: []string{queued1, queued2},
			left:  []string{queued1},
		},
		"a blocker that the filters let in": {
			rows:   []map[string]any{row(queued1)},
			tasks:  map[string]*stubTask{queued1: bug(queued2), queued2: bug()},
			want:   []string{moved1, "APP-0001 (pending)"},
			asked:  []string{queued1, queued2},
			moved:  map[string]string{queued1: statePending},
			starts: []string{queued1},
		},
		// The task lands before the task that waits for it.
		"a moved task waits for a task with such a blocker": {
			rows:  []map[string]any{row(queued1), {"ref": queued3, "after": []string{queued1}}},
			tasks: map[string]*stubTask{queued1: bug(queued2), queued2: docs(), queued3: bug()},
			want: []string{
				moved2, "APP-0001 (pending) APP-0003 (pending)", waited1,
				"APP-0001: it waits for APP-0002, which the queue filters leave out",
			},
			asked:  []string{queued1, queued3, queued2},
			moved:  map[string]string{queued1: statePending, queued3: statePending},
			starts: []string{queued1},
		},

		// No run holds the task APP-0002. The triage refuses it when the
		// filters leave out a task on the chain of its blockers.
		"a chain to a task outside both runs": {
			rows:  []map[string]any{row(queued1)},
			tasks: map[string]*stubTask{queued1: bug(queued2), queued2: bug(queued3), queued3: docs()},
			want: []string{
				left1,
				"APP-0001: it waits for APP-0002, which waits for APP-0003, which the queue filters leave out",
			},
			asked: []string{queued1, queued2, queued3},
			left:  []string{queued1},
		},
		"a chain to a pending task of the earlier run": {
			rows:  []map[string]any{row(queued1), row(queued3)},
			tasks: map[string]*stubTask{queued1: bug(queued2), queued2: bug(queued3), queued3: docs()},
			want: []string{
				left2,
				"APP-0001: it waits for APP-0002, which waits for APP-0003, which the queue filters leave out",
				"APP-0003: " + noBug,
			},
			asked: []string{queued1, queued3, queued2},
			left:  []string{queued1, queued3},
		},
		"a chain to a task that moves": {
			started: []string{queued3},
			rows:    []map[string]any{row(queued1)},
			tasks:   map[string]*stubTask{queued1: bug(queued2), queued2: bug(queued3), queued3: docs()},
			want:    []string{moved2, "APP-0001 (pending) APP-0003 (inflight)"},
			asked:   []string{queued1, queued2},
			moved:   map[string]string{queued1: statePending, queued3: stateInflight},
			starts:  []string{queued1},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			first, second := newQueue(t).earlierSkillRun(tc.started, tc.rows...)

			for _, ref := range tc.noted {
				first.set(ref, stateNoted)
			}

			for ref, held := range tc.tasks {
				first.aven(ref, held)
			}

			assert.Equal(t, tc.want, second.inPlaceOf(first, "--label", "bug"))
			assert.Equal(t, tc.asked, second.shownRefs())
			assert.Equal(t, append([]string{}, tc.left...), first.state().refs(states...))
			assert.Equal(t, append([]string{}, tc.left...), first.state().refs(statePending))

			moved := tc.moved
			if moved == nil {
				moved = map[string]string{}
			}

			assert.Equal(t, moved, second.states())

			// next gives each started task a new launch only after args.
			assert.Equal(t, append([]string{}, tc.starts...), second.next())

			for _, ref := range tc.started {
				assert.True(t, has(second.taskDir(ref), taskFile))
			}
		})
	}
}

func TestInitMovesPendingTaskThatEarlierRunStarted(t *testing.T) {
	t.Parallel()

	// The start set the aven status of the task to active, which the
	// filters leave out.
	first, second := newQueue(t).earlierSkillRun([]string{ref})
	first.set(ref, statePending)
	first.write("work\n", first.worktree(ref), "work.txt")
	first.aven(ref, &stubTask{Status: "active"})

	assert.Equal(t, []string{
		"moved 1 unfinished task of that run to the new run:", ref + " (pending)",
	}, second.inPlaceOf(first, "--status", "todo"))
	assert.Empty(t, second.shownRefs())
	assert.Empty(t, first.states())
	assert.True(t, has(second.taskDir(ref), taskFile))

	// The new run resumes the worktree of the task.
	assert.Equal(t, []string{ref}, second.next())
	assert.Equal(t, "work\n", second.read(second.worktree(ref), "work.txt"))
}

func TestStatusNamesCycleThatInitCloses(t *testing.T) {
	t.Parallel()

	// aven records the dependency after the triage of the earlier run.
	waits := map[string]any{"ref": queued1, "after": []string{queued2}}
	first, second := newQueue(t).earlierSkillRun(nil, waits, row(queued2))
	first.aven(queued1, &stubTask{})
	first.aven(queued2, &stubTask{DependsOn: []string{queued1}})
	second.inPlaceOf(first, "--status", "todo")

	assert.Empty(t, second.next())
	assert.Contains(t, second.cmd("status"), "\nstuck APP-0001 waits for APP-0002, which waits for APP-0001 | t\n")
}

// The earlier session can change a task while init asks aven about it. A
// start sets the task to inflight and creates its directory, and each of the
// two changes alone moves the task.
func TestInitMovesTaskThatStartsWhileInitAsksAven(t *testing.T) {
	t.Parallel()

	for _, state := range []string{stateInflight, statePending} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()

			first, second := newQueue(t).earlierSkillRun(nil, row(ref))
			hook := proc.Join("mkdir", "-p", first.taskDir(ref))

			if state == stateInflight {
				st := first.state()
				st.Tasks[ref].State = stateInflight
				hook = proc.Join("cp", first.encode(st, first.tmp, "changed.json"), filepath.Join(first.run, stateFile))
			}

			first.aven(ref, &stubTask{Labels: []string{"docs"}, Hook: hook})

			assert.Equal(t, []string{
				"moved 1 unfinished task of that run to the new run:", ref + " (" + state + ")",
			}, second.inPlaceOf(first, "--label", "bug"))
			assert.Equal(t, []string{ref}, second.shownRefs())
			assert.Empty(t, first.states())
			assert.Equal(t, map[string]string{ref: state}, second.states())
		})
	}
}

// A task that an earlier version of the program wrote can record the branch
// of a pull request without a task directory. Init counts that task as a
// task that the earlier run has not started.
func TestInitRecordsPullRequestBranchOfTaskThatRemains(t *testing.T) {
	t.Parallel()

	const branch = "fix/docs"

	// The start of the other task creates the work clone.
	f := newGitFixture(t)
	f.labels("bug", "docs")

	first, second := f.earlierSkillRun([]string{queued1}, row(ref))
	first.git(first.clone(), "branch", branch)
	first.edit(func(st *state) { st.Tasks[ref].Branch, st.Tasks[ref].PR = branch, pullURL })
	first.aven(ref, &stubTask{Labels: []string{"docs"}})

	assert.Equal(t, []string{
		"left 1 task with the branch of a pull request in that run:",
		ref + " " + branch + " pr=" + pullURL,
		"moved 1 unfinished task of that run to the new run:",
		"APP-0001 (inflight)",
		"left 1 pending task that the queue filters leave out in that run:",
		ref + ": " + noBug,
	}, second.inPlaceOf(first, "--label", "bug"))
	assert.Equal(t, map[string]*leftWork{ref: {Branch: branch, PR: pullURL}}, second.state().Left)
}
