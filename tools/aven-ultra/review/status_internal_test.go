package review

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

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

	cfg := f.state().Config
	assert.Equal(t, "main", cfg.Base)
	assert.Equal(t, 2, cfg.Rounds, "the default cap")

	f.cmd("config", "--limit", "3", "--rounds", "5")

	cfg = f.state().Config
	assert.Equal(t, []int{3, 5}, []int{cfg.Limit, cfg.Rounds})
	assert.Contains(t, f.cmd("status"), "run="+f.run+"\n")
}

func TestInitRefuses(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		setUp func(f *fixture)
		err   string
		flags []string
	}{
		"no directory of records": {
			setUp: func(f *fixture) { f.noRuns = true },
			err:   "the variable " + runs.Dir + " names no directory",
		},
		"the prefix of a project": {flags: []string{"--project", "APP"}, err: "Pass --project app"},
		"an unknown project":      {flags: []string{"--project", "x"}, err: "does not know the project x"},
		"an unknown label":        {flags: []string{"--label", "nope"}, err: "does not know the label nope"},
		"a task that is no epic":  {flags: []string{"--epic", "APP-0001"}, err: "APP-0001 is not an epic"},
		"an unknown epic":         {flags: []string{"--epic", "APP-9999"}, err: "does not know the task APP-9999"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.task("APP-0001")

			if tc.setUp != nil {
				tc.setUp(f)
			}

			err := f.refused(append([]string{"init", "--run", f.run, "--project", "app"}, tc.flags...)...)
			assert.Contains(t, err, tc.err)
			assert.False(t, has(f.run))
		})
	}
}

func TestInitRefusesWhileRunIsUnfinished(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	init := []string{"init", "--run", f.run, "--project", "app"}

	err := f.refused(init...)
	assert.Contains(t, err, "holds 1 unfinished task and 0 unsettled asks. Continue that run.")
	assert.Contains(t, err, "run defer for its asks")

	f.result("APP-0001", approved(docsIssue("")))
	assert.Contains(t, f.refused(init...), "holds 0 unfinished tasks and 1 unsettled ask.")

	f.cmd("answer", "A1", "Skip")

	// The new run keeps the directory of the earlier run.
	assert.Contains(t, f.init("--pass", "2"), "run="+f.run+"-2\n")
}

func TestInitThatCannotWriteRecordKeepsEarlierRun(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only directory")
	}

	f := newFixture(t)
	f.init()

	record := f.record()
	require.NoError(t, os.Chmod(filepath.Dir(record), 0o555))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(filepath.Dir(record), 0o755)) })

	err := f.refused("init", "--run", filepath.Join(f.tmp, "second"), "--project", "app")
	assert.Contains(t, err, "init cannot record the run in "+record)
	assert.Contains(t, f.cmd("status"), "run="+f.run+"\n")
}

func TestRunOfAnotherHost(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()

	record := f.record()
	f.encode(runs.Record{Repo: f.repo, Run: f.run, Host: "another-host"}, record)

	// The directory still exists on this host, so the commands take the
	// run.
	assert.Contains(t, f.cmd("status"), "run="+f.run+"\n")
	require.NoError(t, os.RemoveAll(f.run))

	for _, args := range [][]string{{"status"}, {"next"}, {"config", "--limit", "3"}} {
		err := f.refused(args...)
		assert.Contains(t, err, "the host another-host recorded the run at "+f.run+" in "+record+", and that directory"+
			" does not exist on this host, so the run belongs to another host. This host has no run of this repository."+
			" Start one with init")
		assert.NotContains(t, err, "no run found")
	}

	f.init()
	assert.NotContains(t, f.read(record), "another-host")
}

func TestMissingRun(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	assert.Contains(t, f.refused("status"), "no run found, because this host records no run of the repository in "+
		filepath.Join(f.tmp, "runs", skillName)+"/")

	f.init()

	record := f.record()
	require.NoError(t, os.RemoveAll(f.run))
	assert.Contains(
		t,
		f.refused("status"),
		"no run found, because "+record+" names the run at "+f.run+", which holds no"+
			" state.json. Start one with init",
	)

	f.write(`{"run": `, record)

	for _, args := range [][]string{{"status"}, {"next"}, {"config", "--limit", "3"}} {
		assert.Contains(t, f.refused(args...), "no run found, because the command cannot read the record "+record+" (")
	}

	f.init()
	assert.Contains(t, f.cmd("status"), "run="+f.run+"\n")
}

func TestCommandOutsideRepository(t *testing.T) {
	t.Parallel()

	f := newGitFixture(t)
	f.repo = f.tmp
	assert.Contains(t, f.refused("status"), "run this from inside a git repository")
}

func TestStatusPrintsSettings(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001", stubTask{IsEpic: true})

	f.session = "first"

	out := f.init(
		"--status", "active", "--priority", "high", "--label", "bug", "--epic", "app-0001", "--epic", "APP-0001",
		"--model", "reviser=opus", "--model", "default=fable", "--manual", "--base", "main",
	)
	assert.Contains(t, out, "project: app  base: main  pass: 1  limit: 5  rounds: 2  queue: manual\n"+
		"filters: --status active --priority high --label bug --epic APP-0001\n"+
		"models: default=fable reviser=opus\nsession: first\n"+
		"tasks: pending=0 inflight=0 waiting=0 reviewed=0 closed=0 noted=0\nended: ")

	f.session = "second"
	out = f.cmd("config", "--model", "reviser=")
	assert.Contains(t, out, "models: default=fable\nsession: second\n")

	f.session = "third"
	assert.Contains(t, f.cmd("status"), "session: second (another session)\n")
}

func TestPause(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001")
	f.init()
	assert.NotContains(t, f.cmd("status"), "paused")
	assert.Regexp(t, "^the run is not paused\nACTION Run ", f.cmd("resume"))

	out := f.cmd("pause")
	assert.Regexp(t, "^paused the run\n", out)
	assert.Regexp(t, "^Tell the user", f.paused(out))
	assert.Regexp(t, "^Tell the user", f.paused(f.cmd("next")))
	assert.Equal(t, map[string]string{"APP-0001": statePending}, f.states())

	out = f.cmd("status")
	assert.Contains(t, out, "\npaused: ")
	f.paused(out)

	assert.Regexp(t, "^resumed the run\nACTION Run `aven-ultra review next`", f.cmd("resume"))
	assert.NotContains(t, f.cmd("status"), "paused")
	assert.Equal(t, []string{"APP-0001"}, refs(f.launch()))
}

// A caller can pipe a command into a program such as head, which closes the
// pipe early. The write to that pipe then kills the command.
func TestClosedPipeKeepsState(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		check func(t *testing.T, f *fixture)
	}{
		"pause": {
			check: func(t *testing.T, f *fixture) {
				t.Helper()
				assert.True(t, f.state().Paused)
			},
		},
		"next": {
			check: func(t *testing.T, f *fixture) {
				t.Helper()
				assert.Equal(t, map[string]string{"APP-0001": stateInflight, "APP-0002": stateInflight}, f.states())
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.task("APP-0001")
			f.task("APP-0002")
			f.init()

			read, write, err := os.Pipe()
			require.NoError(t, err)
			require.NoError(t, read.Close())

			cmd := f.command(realLoop, name)
			cmd.Stdout = write

			var exit *exec.ExitError

			require.ErrorAs(t, cmd.Run(), &exit)
			require.NoError(t, write.Close())
			tc.check(t, f)
		})
	}
}

// paused returns the action of an output of a paused run, after the text
// about the pause.
func (f *fixture) paused(out string) string {
	f.t.Helper()

	rest, ok := strings.CutPrefix(
		f.action(out),
		"The run is paused, so `aven-ultra review next` does not start a task."+
			" When the user asks to continue the run, run `aven-ultra review resume`. Until then: ",
	)
	require.True(f.t, ok, out)
	assert.NotContains(f.t, rest, "The run is paused")
	assert.NotContains(f.t, strings.ToLower(rest), "run `aven-ultra review next`")

	return rest
}

func TestPausedRunFinishesLaunchesAndQuestions(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.task("APP-0001")
	f.task("APP-0002")
	f.init("--limit", "2")
	f.launch()
	f.task("APP-0003")
	f.paused(f.cmd("pause"))

	out := f.result("APP-0001", asking(retryQuestion(), retryQuestion()))
	assert.Regexp(t, `^End the turn\. 1 agent runs`, f.paused(out))

	// No task can start, so the last result leads to the questions.
	assert.Regexp(t, "^ask:", f.paused(f.result("APP-0002", approved(docsIssue("")))))
	assert.Regexp(t, "^Follow ", f.paused(f.cmd("asks")))
	assert.Regexp(t, "^Follow ", f.paused(f.cmd("asks", "--short")))
	assert.Regexp(t, "^Record the answer", f.paused(f.cmd("answer", "A1", "Retry")))
	f.paused(f.cmd("answer", "A2", "Retry"))
	assert.Contains(t, f.paused(f.cmd("answer", "A3", "Create and review")), "aven-ultra review file A3")
	assert.Regexp(t, "^File the task", f.paused(f.cmd("status")))

	f.task("APP-0004")
	assert.Regexp(t, "^Tell the user", f.paused(f.cmd("add", "APP-0004", "--issue", "A3")))
	assert.Regexp(t, "^Tell the user", f.paused(f.cmd("set", "APP-0004", "noted", "--note", "dropped")))
	assert.NotContains(t, f.cmd("next"), "AGENT {")

	f.cmd("resume")
	assert.Equal(t, []string{"APP-0001", "APP-0003"}, refs(f.launch()))
}

func TestDeferDuringPause(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.task("APP-0002")
	f.result("APP-0001", asking(retryQuestion()))
	f.cmd("pause")
	assert.Regexp(t, "^Tell the user", f.paused(f.cmd("defer")))
}

func TestRelaunchDuringPauseTakesOnlyInflightTask(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.cmd("config", "--limit", "1")
	f.task("APP-0002")
	f.cmd("add", "APP-0002")
	f.cmd("pause")

	out := f.cmd("relaunch", "APP-0001")
	assert.Contains(t, out, "review APP-0001 ")
	assert.Regexp(t, "^Start the agent", f.paused(out))
	assert.Contains(t, f.refused("relaunch", "APP-0002"), "the run is paused")
	assert.Equal(t, statePending, f.states()["APP-0002"])

	f.cmd("resume")
	assert.Contains(t, f.cmd("relaunch", "APP-0002"), "review APP-0002 ")
}

func TestUsageLimitDuringPauseKeepsLaunch(t *testing.T) {
	t.Parallel()

	// The launch started before the pause, so its agent starts again after
	// the reset. The pending task waits for the end of the pause.
	f := started(t, "APP-0001")
	f.task("APP-0002")
	f.cmd("pause")
	assert.Regexp(t, "^Do not start an agent", f.paused(f.stopped("APP-0001", limitText)))

	out := f.cmd("next", "--usage-reset")
	assert.Equal(t, []string{"APP-0001"}, refs([]launched{f.one(out)}))
	assert.Regexp(t, "^Start one agent", f.paused(out))
}

func TestPauseInAnotherSessionKeepsRelaunches(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.session = "first"
	f.start("APP-0001")

	f.session = "second"

	for _, command := range []string{"pause", "status"} {
		assert.Regexp(t, "^Another session started", f.paused(f.cmd(command)))
	}

	for _, command := range []string{"resume", "status"} {
		assert.Regexp(t, "^Another session started", f.action(f.cmd(command)))
	}
}

func TestPausedRunEnds(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")
	f.cmd("pause")
	assert.Equal(t, "The run has ended. Write the report.", f.action(f.result("APP-0001", approved())))
	assert.Contains(t, f.cmd("status"), "\nended:")
}

func TestEachActionNamesLowDisk(t *testing.T) {
	t.Parallel()

	const low = `^The disk has \d+ GB free, less than the floor of 1000000 GB\. Free space first, as the Disk rule of` +
		` SKILL\.md says\. Then: `

	f := newFixture(t)
	f.task("APP-0001")
	f.init("--disk-floor-gb", "1000000")
	assert.Regexp(t, low+"Run `aven-ultra review next`", f.next())
	assert.Regexp(t, low+"Start one agent per AGENT line", f.action(f.cmd("next")))
	assert.Regexp(t, low+"The run is paused", f.action(f.cmd("pause")))

	f.cmd("config", "--disk-floor-gb", "0")
	assert.Regexp(t, "^The run is paused", f.next())
	assert.Regexp(t, `^End the turn\.`, f.action(f.cmd("resume")))

	// No agent of an ended run builds.
	f.cmd("config", "--disk-floor-gb", "1000000")
	assert.Regexp(t, `^The run has ended\.`, f.action(f.result("APP-0001", approved())))
}

func TestDefaultDiskFloor(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.cmd("init", "--run", f.run, "--project", "app")
	assert.Equal(t, 30, *f.state().Config.DiskFloorGB)
	f.cmd("config", "--limit", "3")
	assert.Equal(t, 30, *f.state().Config.DiskFloorGB)

	// The state of an earlier version does not hold a floor.
	assert.Equal(t, 30, (&config{}).diskFloor())

	const floor = 30 << 30

	assert.Regexp(t, `^The disk has 29 GB free, less than the floor of 30 GB\.`, lowDisk(30, floor-1))
	assert.Empty(t, lowDisk(30, floor))
	assert.Empty(t, lowDisk(-1, 0))
}

// installSkill installs a skill for the session first, and it returns the
// path of its SKILL.md.
func (f *fixture) installSkill() string {
	f.t.Helper()

	f.session = "first"
	f.write("questions\n", f.reference("questions.md"))

	return f.write("skill\n", f.config, "skills", skillName, "SKILL.md")
}

// notice matches the instruction to read SKILL.md again.
var notice = regexp.MustCompile(
	`(?:^|\n)ACTION The installed aven-ultrareview skill changed after this session loaded it\. Unless your context` +
		` still holds the whole text of version (\w+) of (\S+), read that file now\. A summary that says you read it` +
		` does not count\..* Then: `,
)

// version returns the version of the skill that the ACTION line of an
// output names.
func (f *fixture) version(out string) string {
	f.t.Helper()

	found := notice.FindAllStringSubmatch(out, -1)
	require.Len(f.t, found, 1, out)
	assert.Equal(f.t, filepath.Join(f.config, "skills", skillName, "SKILL.md"), found[0][2])

	return found[0][1]
}

func TestEachCommandNamesSkillChange(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	main := f.installSkill()
	f.task("APP-0001")
	assert.NotRegexp(t, notice, f.init())
	assert.NotRegexp(t, notice, f.cmd("status"))

	loaded := f.state().Loaded["first"]
	f.write("another\n", main)

	out := f.cmd("status")
	version := f.version(out)
	assert.NotEqual(t, loaded, version)
	assert.Contains(t, out, " Then: Run `aven-ultra review next`")

	// A compaction can drop the text that the session read after the first
	// line, so each later line repeats the instruction.
	for _, tc := range []struct{ out, then string }{
		{f.cmd("next"), "Start one agent per AGENT line"},
		{f.cmd("pause"), "The run is paused"},
		{f.result("APP-0001", approved()), "The run has ended"},
	} {
		assert.Equal(t, version, f.version(tc.out))
		assert.Contains(t, tc.out, " Then: "+tc.then)
	}

	f.cmd("resume")
	f.task("APP-0002")
	f.write("other questions\n", f.reference("questions.md"))
	assert.NotEqual(t, version, f.version(f.cmd("add", "APP-0002")), "a second change")
	f.launch()
	f.result("APP-0002", approved())

	// The session read the later version, so it must read the version that
	// it loaded again. A new run also tells the session to read the file.
	f.write("skill\n", main)
	f.write("questions\n", f.reference("questions.md"))
	f.task("APP-0003")
	assert.Equal(t, loaded, f.version(f.init()))
}

func TestSkillChangeInConfigDirectoryWithBracket(t *testing.T) {
	t.Parallel()

	// A bracket has a meaning of its own in a glob pattern.
	for _, name := range []string{"config[1]", "config["} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.config = filepath.Join(f.tmp, name)
			f.installSkill()
			f.task("APP-0001")
			assert.NotRegexp(t, notice, f.init())

			f.write("other questions\n", f.reference("questions.md"))
			f.version(f.cmd("status"))
		})
	}
}

func TestNewSessionLoadedInstalledSkill(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	main := f.installSkill()
	f.task("APP-0001")
	f.init()
	f.write("second\n", main)

	// The status command records the version, and it does not claim the
	// run. So a switch between it and the next command still shows.
	f.session = "second"
	assert.NotRegexp(t, notice, f.cmd("status"))
	assert.Equal(t, "first", f.state().Session)
	f.write("third\n", main)
	f.version(f.cmd("next"))

	// The commands of the second session do not hide the change from the
	// first one.
	f.session = "first"
	f.version(f.cmd("status"))
}

func TestSkillChangeWithoutRecordedVersion(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	main := f.installSkill()
	f.task("APP-0001")

	f.session = ""
	f.init()
	f.write("another\n", main)
	assert.NotRegexp(t, notice, f.cmd("status"), "a command outside a session")
	assert.Empty(t, f.state().Loaded)

	// The state of an earlier version does not hold a version.
	f.edit(func(st *state) { st.Loaded = nil })

	f.session = "first"
	assert.NotRegexp(t, notice, f.cmd("status"))
	f.write("third\n", main)
	f.version(f.cmd("status"))
}

func TestActionNamesInstalledSkill(t *testing.T) {
	t.Parallel()

	f := started(t, "APP-0001")

	const file = "/skills/aven-ultrareview/references/resume.md gives the steps."

	assert.Contains(t, f.stopped("APP-0001", limitText), f.config+file)

	f.noConfig = true
	assert.Contains(t, f.next(), f.tmp+"/.claude"+file)
}
