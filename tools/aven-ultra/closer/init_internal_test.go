package closer

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

const (
	// skippedLabel is the label that the queue filter of a configured run
	// skips.
	skippedLabel = "wontfix"

	// coveredGlob is the shared glob of a configured run, and coveredFile is
	// a file that the glob covers.
	coveredGlob = "*/tools/mcp/*"
	coveredFile = "tools/mcp/render.go"
)

// callerFiles lists the files that the orchestrator writes into a run
// directory. A new run must start without the files of an earlier run.
var callerFiles = []string{"rules.md", runNotes}

// sessionRun returns the fixture with another session and with another run
// directory. Every file is common to both fixtures.
func (f *fixture) sessionRun(session, name string) *fixture {
	other := f.in(session)
	other.run = filepath.Join(f.tmp, name)

	return other
}

// initConfigured starts a run that sets each config value that a new run must
// not inherit. Its directory holds each file of callerFiles.
func (f *fixture) initConfigured() {
	f.t.Helper()
	f.labels(skippedLabel)
	f.init(
		"--limit", "8", "--model", "reviewer=opus", "--check", "sh check.sh", "--health", "docker version",
		"--step-timeout", "90", "--shared", coveredGlob, "--skip-label", skippedLabel,
	)

	for _, name := range callerFiles {
		f.write("the "+name+" of "+f.run+"\n", f.run, name)
	}
}

// configuredTask starts a configured run that holds one task in a state, or
// no task when the state is empty.
func (f *fixture) configuredTask(state string) {
	f.t.Helper()
	f.initConfigured()

	if state != "" {
		f.triage(row(ref))
		f.set(ref, state)
	}
}

// assertUnconfigured checks that a run holds the default config and none of
// the files of callerFiles.
func (f *fixture) assertUnconfigured() {
	f.t.Helper()

	cfg := f.state().Config
	assert.Equal(f.t, defaultLimit, cfg.Limit)
	assert.Empty(f.t, cfg.Models)
	assert.Empty(f.t, cfg.Check)
	assert.Empty(f.t, cfg.Health)
	assert.InDelta(f.t, defaultStepTimeout, cfg.StepTimeout, 0)
	assert.Equal(f.t, defaultShared, cfg.Shared)
	assert.Empty(f.t, cfg.Filters)

	for _, name := range callerFiles {
		assert.False(f.t, has(f.run, name), name)
	}
}

// assertRecorded checks that the commands find the run of the fixture.
func (f *fixture) assertRecorded() {
	f.t.Helper()
	assert.True(f.t, strings.HasPrefix(f.cmd("status"), "run="+f.run+"\n"))
}

// stateText returns the text of the state file.
func (f *fixture) stateText() string {
	f.t.Helper()

	return f.read(f.run, stateFile)
}

func TestInitRecordsRunOutsideGitConfig(t *testing.T) {
	t.Parallel()

	f := newGitFixture(t)

	// A sandboxed command cannot write the git config of the repository.
	// Git refuses each write of its config while its lock file exists, so
	// the lock file stands in for the sandbox.
	f.write("", f.repo, ".git", "config.lock")

	config := f.read(f.repo, ".git", "config")

	f.init()
	assert.Equal(t, config, f.read(f.repo, ".git", "config"))

	host, err := os.Hostname()
	require.NoError(t, err)

	var record runs.Record

	f.decode(&record, f.record())
	assert.Equal(t, runs.Record{Repo: f.repo, Run: f.run, Host: host}, record)

	f.cmd("config", "--limit", "3")
	assert.Equal(t, 3, f.state().Config.Limit)
	f.assertRecorded()
}

func TestInitAddsSharedGlobsToDefaults(t *testing.T) {
	t.Parallel()

	defaults := []string{
		"*_test.*", "*/test_*", "*.test.*", "*.spec.*", "*/tests/*", "*/testdata/*", "*/__tests__/*",
	}

	tests := map[string]struct {
		flags []string
		want  []string
	}{
		"no flag": {want: defaults},
		"flags keep their order, and a default glob appears once": {
			flags: []string{"--shared", "*/main.go", "--shared", "*_test.*", "--shared", "*/home/claude.nix"},
			want:  append(slices.Clone(defaults), "*/main.go", "*/home/claude.nix"),
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.init(tc.flags...)
			assert.Equal(t, tc.want, f.state().Config.Shared)
		})
	}
}

func TestInitReplacesRun(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// state is the state of the task of the first run. It is empty for
		// a run without a task.
		state string
		flags []string
	}{
		"a landed task":              {state: stateLanded},
		"a noted task":               {state: stateNoted},
		"a closed task":              {state: stateClosed},
		"--force and no task":        {flags: []string{"--force"}},
		"--force and pending task":   {state: statePending, flags: []string{"--force"}},
		"--force and inflight task":  {state: stateInflight, flags: []string{"--force"}},
		"--force and approved task":  {state: stateApproved, flags: []string{"--force"}},
		"--force and a proposed one": {state: stateProposed, flags: []string{"--force"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			first := newFixture(t)
			first.configuredTask(tc.state)

			before := first.stateText()
			second := first.sessionRun("", "second")

			assert.Contains(t, second.init(tc.flags...), "replaced the run at "+first.run+"\n")
			assert.Empty(t, second.state().Tasks)
			second.assertUnconfigured()
			second.assertRecorded()
			assert.Equal(t, before, first.stateText())

			for _, name := range callerFiles {
				assert.True(t, has(first.run, name), name)
			}
		})
	}
}

func TestInitRefusesToReplaceUnfinishedRun(t *testing.T) {
	t.Parallel()

	const (
		unfinished = "has not ended, and this session continues it"
		unstarted  = "holds no task yet, and this session continues it"
	)

	tests := map[string]struct {
		state string
		err   string
	}{
		"a pending task":   {state: statePending, err: unfinished},
		"an inflight task": {state: stateInflight, err: unfinished},
		"an approved task": {state: stateApproved, err: unfinished},
		"a proposed task":  {state: stateProposed, err: unfinished},
		"no task":          {err: unstarted},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			first := newFixture(t)
			first.configuredTask(tc.state)

			before := first.stateText()
			second := first.sessionRun("", "second")

			err := second.refused("init", "--run", second.run)
			assert.Contains(t, err, "the run at "+first.run+" "+tc.err)
			assert.Contains(t, err, "--force")
			assert.False(t, has(second.run))
			assert.Equal(t, before, first.stateText())
			first.assertRecorded()
		})
	}
}

func TestInitTakesNextFreeDirectory(t *testing.T) {
	t.Parallel()

	first := newFixture(t)
	first.initConfigured()

	made := []*fixture{first}

	// Each init names the directory of the first run, and state is the state
	// in which the task of the run before it ends.
	for _, step := range []struct {
		state string
		name  string
		flags []string
	}{
		{state: stateLanded, name: "run-2"},
		{state: stateNoted, name: "run-3"},
		{state: statePending, flags: []string{"--force"}, name: "run-4"},
	} {
		first.triage(row(ref))
		first.set(ref, step.state)

		before := make([]string, 0, len(made))
		for _, earlier := range made {
			before = append(before, earlier.stateText())
		}

		next := first.sessionRun("", step.name)
		assert.Contains(t, first.init(step.flags...), "run="+next.run+" ")
		assert.Empty(t, next.state().Tasks)
		next.assertUnconfigured()
		next.assertRecorded()

		for n, earlier := range made {
			assert.Equal(t, before[n], earlier.stateText())
		}

		made = append(made, next)
	}
}

func TestInitForceFreesOnlyNamedDirectory(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	// Each of the two directories holds the files of an earlier run and no
	// state file.
	beside := f.run + "-2"

	for _, dir := range []string{f.run, beside} {
		f.write("", dir, tasksDir, "APP-0009", taskFile)
	}

	assert.Contains(t, f.init("--force"), "run="+f.run+" ")

	third := f.sessionRun("", "run-3")
	assert.Contains(t, f.init("--force"), "run="+third.run+" ")
	assert.Empty(t, third.state().Tasks)

	entries, err := os.ReadDir(filepath.Join(third.run, tasksDir))
	require.NoError(t, err)
	assert.Empty(t, entries)
	assert.False(t, has(beside, stateFile))
	assert.True(t, has(beside, tasksDir, "APP-0009", taskFile))
}

func TestInitThatCannotWriteRecordKeepsEarlierRun(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	first, second := f.sessionRun("first", "first"), f.sessionRun("second", "second")
	first.init()

	record := f.record()
	restore := f.refuseWrites(filepath.Dir(record))

	assert.Contains(t, second.refused("init", "--run", second.run), "init cannot record the run in "+record)
	assert.False(t, has(second.run))
	assert.Contains(t, second.cmd("status"), "run="+first.run+"\n")

	// A retry takes the same directory.
	restore()
	second.init()
	assert.Equal(t, "second", second.state().Session)
	second.assertRecorded()
}

func TestVersionCoversTextOfSkill(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()

	first := f.state().Skill
	assert.Regexp(t, `^[0-9a-f]{12}$`, first)

	// installed returns the version that the next init records.
	installed := func() string {
		f.init("--force")

		var record runs.Record

		f.decode(&record, f.record())

		made := *f
		made.run = record.Run

		return made.state().Skill
	}

	moved := filepath.Join(f.tmp, "moved")
	require.NoError(t, os.CopyFS(moved, os.DirFS(f.config)))

	f.config = moved

	assert.Equal(t, first, installed(), "the same files in another place")

	f.write("{}\n", f.reference("data.json"))
	assert.Equal(t, first, installed(), "a file that the session does not read")

	versions := []string{first}

	for _, change := range []func(){
		func() { f.changeSkill("SKILL.md") },
		func() { f.changeSkill("references/landing.md") },
		func() { f.write("The setup.\n", f.reference("setup.md")) },
	} {
		change()

		version := installed()
		assert.NotContains(t, versions, version)

		versions = append(versions, version)
	}
}

func TestRunRecordsSessionOfEachChange(t *testing.T) {
	t.Parallel()

	first := newFixture(t).in("first")
	first.init()
	assert.Equal(t, "first", first.state().Session)

	// Another session continues only a run that has a task.
	first.triage(row(ref))

	for _, step := range []struct {
		session string
		want    string
		args    []string
	}{
		{args: []string{"status"}, session: "second", want: "first"},
		{args: []string{"untriaged"}, session: "second", want: "first"},
		{args: []string{"config", "--limit", "7"}, session: "second", want: "second"},
		{args: []string{"config", "--limit", "6"}, want: "second"},
		{args: []string{"set", ref, statePending}, session: "third", want: "third"},
	} {
		first.in(step.session).cmd(step.args...)
		assert.Equal(t, step.want, first.state().Session, step.args)
	}
}

func TestStatusNamesOriginOfRun(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		earlier string
		later   string

		// session is the text of the session line.
		session string
		changed bool
	}{
		"the same version and the same session": {earlier: "first", later: "first", session: "first"},
		"another version":                       {earlier: "first", later: "first", changed: true, session: "first"},
		"another session": {
			earlier: "first", later: "second",
			session: "first, and this command runs in another session, second",
		},
		"a command outside a session": {
			earlier: "first", session: "first, and this command runs outside a session",
		},
		"a run that records no session": {later: "second", session: "not recorded"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			first := newFixture(t).in(tc.earlier)
			first.init()
			first.triage(row(ref))

			skill := first.state().Skill

			if tc.changed {
				first.changeSkill("SKILL.md")

				skill += ", and this command comes from another version, " + first.version()
			}

			later := first.in(tc.later)
			assert.Equal(t, []string{skill}, later.status("skill"))
			assert.Equal(t, []string{tc.session}, later.status("session"))
		})
	}
}

func TestRunWithoutVersionAndSessionContinues(t *testing.T) {
	t.Parallel()

	first := newFixture(t).in("first")
	first.init()
	first.triage(row(ref))

	version := first.state().Skill

	first.dropKeys("skill", "session")

	second := first.in("second")
	assert.Equal(
		t, []string{"not recorded, and this command comes from version " + version}, second.status("skill"),
	)
	assert.Equal(t, []string{"not recorded"}, second.status("session"))
	assert.Equal(t, []string{"continue this run"}, second.status("setup"))

	// The first command that changes the run records its session.
	second.cmd("config", "--limit", "7")
	assert.Equal(t, "second", second.state().Session)
	assert.Empty(t, second.state().Skill)
}

func TestCommandsRefuseRepositoryWithoutRun(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	for _, name := range []string{"status", "next", "watch"} {
		err := f.refused(name)
		assert.Contains(
			t,
			err,
			"no run found for this repository, because this host records no run of the repository in "+
				f.runsDir()+"/",
		)
		assert.Contains(t, err, "Start a run with init")
	}
}

func TestCommandsRefuseMissingDirectoryOfRecords(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.env[runs.Dir] = ""

	for _, args := range [][]string{{"status"}, {"init", "--run", f.run}} {
		assert.Contains(t, f.refused(args...), "the variable "+runs.Dir+" names no directory")
	}

	assert.False(t, has(f.run))
}

func TestInitReplacesUnreadableRecord(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	first, second := f.sessionRun("first", "first"), f.sessionRun("second", "second")
	first.configuredTask(stateInflight)

	record := f.write(`{"run": `, f.record())
	assert.Contains(t, second.refused("status"),
		"no run found for this repository, because the command cannot read the record "+record+" (")

	second.init()
	second.assertRecorded()
}

func TestRunOfAnotherHost(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	first, second := f.sessionRun("first", "first"), f.sessionRun("second", "second")
	first.configuredTask(stateInflight)

	record := f.encode(runs.Record{Repo: f.repo, Run: first.run, Host: "another-host"}, f.record())

	// The directory still exists on this host, so the commands take the
	// run.
	first.assertRecorded()
	require.NoError(t, os.RemoveAll(first.run))

	cause := "the host another-host recorded the run at " + first.run + " in " + record +
		", and that directory does not exist on this host"

	for _, args := range [][]string{{"status"}, {"next"}, {"config", "--limit", "3"}} {
		err := second.refused(args...)
		assert.Contains(t, err, cause+", so the run belongs to another host. This host has no run of this repository."+
			" Start a run with init")
		assert.NotContains(t, err, "no run found")
	}

	assert.Contains(t, second.init(), "replaced a run that init cannot read, because "+cause)
	assert.NotContains(t, f.read(record), "another-host")
	second.assertRecorded()
}

func TestRunDirectoryWithoutRun(t *testing.T) {
	t.Parallel()

	const (
		missing = ", which holds no state.json"
		unread  = ", and the command cannot read it (reading "
	)

	tests := map[string]struct {
		lose func(f *fixture)
		want string
	}{
		"a directory that is gone": {
			lose: func(f *fixture) { require.NoError(f.t, os.RemoveAll(f.run)) },
			want: missing,
		},
		"a directory without its state file": {
			lose: func(f *fixture) { require.NoError(f.t, os.Remove(filepath.Join(f.run, stateFile))) },
			want: missing,
		},
		"a state file that ends early": {
			lose: func(f *fixture) { f.write(`{"config": {`, f.run, stateFile) },
			want: unread,
		},
		"a state file without a config": {
			lose: func(f *fixture) { f.encode(map[string]any{}, f.run, stateFile) },
			want: unread,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			first, second := f.sessionRun("first", "first"), f.sessionRun("second", "second")
			first.configuredTask(stateInflight)
			tc.lose(first)

			cause := f.record() + " names the run at " + first.run + tc.want
			if tc.want == unread {
				cause += filepath.Join(first.run, stateFile)
			}

			for _, args := range [][]string{{"status"}, {"next"}, {"config", "--limit", "3"}} {
				err := second.refused(args...)
				assert.Contains(t, err, "no run found for this repository, because "+cause)
				assert.Contains(t, err, "Start a run with init")
			}

			assert.Contains(t, second.init(), "replaced a run that init cannot read, because "+cause)
			assert.Empty(t, second.state().Tasks)
			second.assertUnconfigured()
			second.assertRecorded()
		})
	}
}
