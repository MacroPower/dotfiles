package closer

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

// The tasks of the first run of a [takeover], each named after its state.
const (
	inflightRef = "APP-0001"
	approvedRef = "APP-0002"
	pendingRef  = "APP-0003"
	notedRef    = "APP-0004"
	landedRef   = "APP-0005"
)

const (
	// setupContinues is the setup line of a run that the session continues, and
	// setupStartsNew is the start of every other setup line.
	setupContinues = "continue this run"
	setupStartsNew = "start a new run with init, because "

	// staleRun is the reason that keeps a session from a run of an earlier
	// version of the skill.
	staleRun = "this run comes from another session and another version of the skill"

	// movedThree is what init prints about the unfinished tasks of a
	// [takeover].
	movedThree = "moved 3 unfinished tasks of that run to the new run:"

	// roundHistory is the review history of the inflight task.
	roundHistory = "## Round 1\n"
)

var (
	// movedRefs lists the tasks that a new run takes from the first run of a
	// [takeover].
	movedRefs = []string{inflightRef, approvedRef, pendingRef, notedRef}

	// rereadLine matches the ACTION line of a session whose skill text
	// changed. After a compaction, the summary can say that the session read
	// the version although the context does not hold its text. So the
	// condition is about the text.
	rereadLine = regexp.MustCompile(`(?m)^ACTION The installed aven-ultraclose skill changed .* Unless your context ` +
		`still holds the whole text of version (\w+) of (\S+), read that file now\. A summary that says you read it ` +
		`does not count\. .* Then: (\S.*)$`)
)

// takeover is a repository whose first run has unfinished tasks. The run
// comes from the session "first". Then a reference file of the skill
// changed, so the session "second" does not continue the run.
type takeover struct {
	first  *fixture
	second *fixture

	// started is the launch of the inflight task.
	started launched

	// before is the state of the first run, and text is its state file.
	before *state
	text   string
}

// newTakeover returns a repository whose first run holds one task per state
// of the refs above. The run started the inflight task and the approved
// task, so each of the two has a directory, a branch, and a worktree.
func (f *fixture) newTakeover() *takeover {
	f.t.Helper()

	first := f.sessionRun("first", "first")
	first.initConfigured()
	first.triage(row(inflightRef), row(approvedRef))

	agents := first.launches(first.cmd("next"))
	require.Len(f.t, agents, 2)
	require.Equal(f.t, inflightRef, agents[0].Task.Ref)

	first.commit(inflightRef)
	first.write(roundHistory, first.taskDir(inflightRef), historyFile)

	rows := []map[string]any{}
	for _, ref := range []string{pendingRef, notedRef, landedRef} {
		rows = append(rows, map[string]any{
			"ref": ref, "files": []string{coveredFile}, "after": []string{inflightRef},
		})
	}

	first.triage(rows...)
	first.set(approvedRef, stateApproved)
	first.set(notedRef, stateNoted)
	first.set(landedRef, stateLanded)
	first.changeSkill("references/landing.md")

	k := &takeover{first: first, second: f.sessionRun("second", "second"), started: agents[0]}

	// The status command records the version of the skill text that its
	// session loaded.
	k.second.cmd("status")

	k.before, k.text = first.state(), first.stateText()

	return k
}

// assertKept checks that the first run keeps its state and its task
// directories, and that the commands still find it.
func (k *takeover) assertKept() {
	k.first.t.Helper()
	assert.Equal(k.first.t, k.text, k.first.stateText())

	for _, ref := range []string{inflightRef, approvedRef} {
		assert.True(k.first.t, has(k.first.taskDir(ref), taskFile), ref)
	}

	assert.False(k.first.t, has(k.second.run))
	assert.True(k.first.t, strings.HasPrefix(k.second.cmd("status"), "run="+k.first.run+"\n"))
}

// assertMoved checks that the new run holds the tasks of movedRefs.
func (k *takeover) assertMoved() {
	k.first.t.Helper()

	tasks := map[string]*task{}
	for _, ref := range movedRefs {
		tasks[ref] = k.before.Tasks[ref]
	}

	assert.Equal(k.first.t, tasks, k.second.state().Tasks)
	assert.Equal(k.first.t, map[string]string{landedRef: stateLanded}, k.first.states())
}

// rereads returns the version of SKILL.md and the action that the one ACTION
// line of a command names for a session whose skill text changed.
func (f *fixture) rereads(out output) (string, string) {
	f.t.Helper()

	text := out.stdout + out.stderr
	require.Equal(f.t, 1, strings.Count(text, "ACTION "), text)

	found := rereadLine.FindStringSubmatch(text)
	require.NotNil(f.t, found, text)
	assert.Equal(f.t, f.skillFile("SKILL.md"), found[2])

	return found[1], found[3]
}

// follows checks that the session of the fixture still follows the text that
// it loaded.
func (f *fixture) follows() {
	f.t.Helper()
	assert.NotContains(f.t, f.cmd("status"), "ACTION The installed")
}

func TestSessionDecidesAboutRun(t *testing.T) {
	t.Parallel()

	const (
		ended      = "this run has ended"
		created    = "this run holds no task, and another session created it"
		version    = "this run holds no task, and another version of the skill created it"
		outside    = "this run holds no task, and this command runs outside a session"
		unrecorded = "this run holds no task, and it records no session"
	)

	tests := map[string]struct {
		// state is the state of the task of the run. It is empty for a run
		// without a task.
		state string

		// earlier is the session of the run, and later is that of the
		// commands after it.
		earlier string
		later   string

		// changed is the file of the skill that changes after the run
		// starts.
		changed string

		// why is the reason for a new run. It is empty when the session
		// continues the run.
		why string

		// drop says that the state records no version and no session.
		drop bool

		// refuses says that a command of the session does not change the
		// run.
		refuses bool
	}{
		"its own run with an unfinished task": {state: statePending, earlier: "first", later: "first"},
		"its own run with no task":            {earlier: "first", later: "first"},
		"its own run that has ended":          {state: stateLanded, earlier: "first", later: "first", why: ended},
		"its own run from another version": {
			state: stateInflight, earlier: "first", later: "first", changed: "SKILL.md",
		},
		"the run of another session": {state: stateApproved, earlier: "first", later: "second"},
		"the run of another session that has ended": {
			state: stateNoted, earlier: "first", later: "second", why: ended, refuses: true,
		},
		"the run of another session with no task": {earlier: "first", later: "second", why: created, refuses: true},
		"its own run with no task from another version": {
			earlier: "first", later: "first", changed: "SKILL.md", why: version,
		},
		"a run with no task that records no version and no session": {later: "second", drop: true, why: version},
		"a run with no task that records no session":                {later: "second", why: unrecorded},
		"a command outside a session and a run with no task":        {earlier: "first", why: outside},
		"a run that records no session": {
			state:   statePending,
			later:   "second",
			changed: "SKILL.md",
		},
		"a command outside a session": {
			state: statePending, earlier: "first", changed: "SKILL.md",
		},
		"an ended run of another session and another version": {
			state: stateClosed, earlier: "first", later: "second", changed: "SKILL.md", why: ended, refuses: true,
		},
		"the run of another session and another SKILL.md": {
			state: statePending, earlier: "first", later: "second", changed: "SKILL.md", why: staleRun, refuses: true,
		},
		"the run of another session and another reference file": {
			state: statePending, earlier: "first", later: "second", changed: "references/landing.md", why: staleRun,
			refuses: true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			first, second := f.sessionRun(tc.earlier, "first"), f.sessionRun(tc.later, "second")
			first.configuredTask(tc.state)

			if tc.drop {
				first.dropKeys("skill", "session")
			}

			if tc.changed != "" {
				f.changeSkill(tc.changed)
			}

			moves := tc.why == staleRun
			setup := setupContinues

			switch {
			case moves:
				setup = setupStartsNew + tc.why + ". init moves its 1 unfinished task to the new run"
			case tc.why != "":
				setup = setupStartsNew + tc.why
			case tc.state == "":
				setup += ", which holds no task yet"
			}

			assert.Equal(t, []string{setup}, second.status("setup"))

			// Each command that changes the run follows the decision.
			before := first.stateText()
			change := []string{"config", "--limit", "3"}

			if tc.refuses {
				assert.Contains(t, second.refused(change...), "this session does not continue the run at "+first.run+
					", because "+tc.why+". Start a new run with init")
				assert.Equal(t, before, first.stateText())
			} else {
				second.cmd(change...)
				assert.Equal(t, 3, first.state().Config.Limit)

				// The command records its session, which can change the
				// decision. So init reads the state that status left.
				first.write(before, first.run, stateFile)
			}

			if tc.why == "" {
				assert.Contains(t, second.refused("init", "--run", second.run), "this session continues it")
				assert.False(t, has(second.run))

				return
			}

			second.init()
			second.assertUnconfigured()

			want := map[string]string{}
			if moves {
				want[ref] = tc.state
			}

			assert.Equal(t, want, second.states())
		})
	}
}

func TestSessionContinuesUnfinishedRunOfAnotherSession(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	first, second := f.sessionRun("first", "first"), f.sessionRun("second", "second")
	first.init()
	first.triage(row(ref), row(otherRef))
	first.set(ref, stateInflight)

	assert.Equal(t, []string{setupContinues}, second.status("setup"))
	assert.Contains(t, second.refused("init", "--run", second.run),
		"the run at "+first.run+" has not ended, and this session continues it")
	assert.False(t, has(second.run))

	// The session then works on the tasks of that run.
	assert.Equal(t, []string{otherRef}, second.next())
	assert.Equal(t, "second", first.state().Session)
	assert.Equal(t, map[string]string{ref: stateInflight, otherRef: stateInflight}, first.states())
	first.assertRecorded()
}

func TestSessionMovesUnfinishedTasksAfterReferenceFileChanged(t *testing.T) {
	t.Parallel()

	k := newFixture(t).newTakeover()
	first, second := k.first, k.second

	assert.Equal(t, []string{
		setupStartsNew + staleRun + ". init moves its 3 unfinished tasks and its 1 noted task to the new run",
	}, second.status("setup"))
	assert.Contains(t, second.refused("next"), "this session does not continue the run at "+first.run)

	assert.Equal(t, []string{
		"replaced the run at " + first.run,
		movedThree,
		inflightRef + " (inflight) " + approvedRef + " (approved) " + pendingRef + " (pending)",
		"moved 1 noted task of that run to the new run:",
		notedRef,
	}, strings.Split(second.init(), "\n")[:5])

	// The new run holds the tasks, and no config and no file of the first
	// run.
	k.assertMoved()
	second.assertUnconfigured()

	later := second.state()
	assert.Equal(t, "second", later.Session)
	assert.Equal(t, second.version(), later.Skill)
	assert.NotEqual(t, k.before.Skill, later.Skill)
	assert.Equal(t, []string{first.run}, later.Replaces)

	// The first run keeps its config and its files.
	assert.Equal(t, k.before.Config, first.state().Config)

	for _, name := range callerFiles {
		assert.True(t, has(first.run, name), name)
	}

	for _, ref := range []string{inflightRef, approvedRef} {
		assert.False(t, has(first.taskDir(ref)), ref)
		assert.True(t, has(second.taskDir(ref), taskFile), ref)
	}

	// So the new run resumes the work of the task as its own.
	relaunch := second.one(second.cmd("args", inflightRef))
	assert.Equal(t, k.started.Task.Worktree, relaunch.Task.Worktree)
	assert.Equal(t, second.taskDir(inflightRef), relaunch.Task.Dir)
	require.NotNil(t, relaunch.Task.Resume)
	assert.Equal(t, 2, relaunch.Task.Resume.Round)
	assert.Equal(t, roundHistory, second.read(relaunch.Task.Dir, historyFile))

	// The first run names a model for the reviewer, and the new run names
	// none. So the relaunch follows the session model.
	assert.Equal(t, map[string]string{roleReviewer: "opus"}, k.before.Config.Models)
	assert.Empty(t, relaunch.agent.Model)

	// The batch continues from the first run, so status names it for the
	// report.
	assert.Equal(t, []string{setupContinues}, second.status("setup"))
	assert.Equal(t, []string{first.run + ", which keeps 1 landed task"}, second.status("earlier run"))
}

func TestInitMovesNoTaskToAnotherTarget(t *testing.T) {
	t.Parallel()

	f := newGitFixture(t)
	k := f.newTakeover()
	init := []string{"init", "--run", k.second.run, "--target"}

	// Each unfinished task starts from main, and each landing of the first
	// run commits on main. A landing on another branch carries the commits
	// of main to it. A landing that proposes a pull request changes how the
	// task ends.
	f.git(f.repo, "switch", "-q", "-c", "release/v1")

	for target, texts := range map[string][]string{
		"release/v1": {
			"each of them starts from its base branch main", "The base branch of the target release/v1 is release/v1",
		},
		"pr:release/v1": {
			"each of them starts from its base branch main", "The base branch of the target pr:release/v1 is release/v1",
		},
		"pr": {
			"each landing of that run commits its task on main",
			"Each landing of the target pr proposes its task as a pull request instead",
		},
	} {
		err := k.second.refused(append(init, target)...)
		for _, text := range append(
			texts, "the run at "+k.first.run+" has unfinished tasks of the target main",
			"Name the target main to move those tasks to the new run", "--force",
		) {
			assert.Contains(t, err, text)
		}

		k.assertKept()
	}

	f.git(f.repo, "switch", "-q", "main")
	assert.Contains(t, k.second.init("--target", "main"), movedThree)
	k.assertMoved()

	cfg := k.second.state().Config
	assert.Equal(t, []string{"main", "main"}, []string{cfg.Target, cfg.Base})
}

func TestInitMovesTasksOfRunWithoutTarget(t *testing.T) {
	t.Parallel()

	// Each landing of a run that records no target commits on its base
	// branch, so that branch is the target.
	k := newFixture(t).newTakeover()
	k.first.dropKeys("config.target")

	k.text = k.first.stateText()

	err := k.second.refused("init", "--run", k.second.run, "--target", targetPR)
	assert.Contains(t, err, "the run at "+k.first.run+" has unfinished tasks of the target main")
	assert.Contains(t, err, "Name the target main to move those tasks to the new run")
	k.assertKept()

	assert.Contains(t, k.second.init(), movedThree)
	k.assertMoved()

	cfg := k.second.state().Config
	assert.Equal(t, []string{"main", "main"}, []string{cfg.Target, cfg.Base})
}

func TestStatusNamesEachEarlierRun(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	k := f.newTakeover()
	k.second.init()
	k.second.set(pendingRef, stateLanded)

	// A session of another version of the skill takes over the second run
	// before its end.
	f.changeSkill("SKILL.md")

	third := f.sessionRun("third", "third")
	third.init()
	assert.Equal(t, []string{k.second.run, k.first.run}, third.state().Replaces)

	keeps := []string{k.second.run + ", which keeps 1 landed task", k.first.run + ", which keeps 1 landed task"}
	assert.Equal(t, keeps, third.status("earlier run"))

	require.NoError(t, os.Remove(filepath.Join(k.first.run, stateFile)))

	texts := third.status("earlier run")
	require.Len(t, texts, 2)
	assert.Equal(t, keeps[0], texts[0])
	assert.Contains(t, texts[1], k.first.run+", whose state.json this command cannot read (")
}

func TestNewRunTakesNotedTasks(t *testing.T) {
	t.Parallel()

	const stuck = "stuck " + pendingRef + " waits for noted " + notedRef + " | t\n"

	// The first run started and noted two tasks, so each has a directory and
	// a branch. The pending task waits for one of them.
	f := newFixture(t)
	first, second := f.sessionRun("first", "first"), f.sessionRun("second", "second")
	first.initConfigured()
	first.triage(row(notedRef), row(otherRef))
	assert.Len(t, first.next(), 2)
	first.triage(map[string]any{"ref": pendingRef, "after": []string{notedRef}})
	first.set(notedRef, stateNoted)
	first.set(otherRef, stateNoted)
	assert.Contains(t, first.cmd("status"), stuck)

	before := first.state().Tasks

	first.changeSkill("SKILL.md")
	assert.Equal(t, []string{
		setupStartsNew + staleRun + ". init moves its 1 unfinished task and its 2 noted tasks to the new run",
	}, second.status("setup"))
	assert.Equal(t, []string{
		"moved 1 unfinished task of that run to the new run:",
		pendingRef + " (pending)",
		"moved 2 noted tasks of that run to the new run:",
		otherRef + " " + notedRef,
	}, strings.Split(second.init(), "\n")[1:5])

	// The new run holds each noted task with its row and its directory, so
	// the pending task keeps waiting.
	assert.Equal(t, before, second.state().Tasks)
	assert.Empty(t, first.state().Tasks)

	for _, ref := range []string{notedRef, otherRef} {
		assert.False(t, has(first.taskDir(ref)), ref)
		assert.True(t, has(second.taskDir(ref), taskFile), ref)
	}

	status := second.cmd("status")
	assert.Contains(t, status, stuck)
	assert.Contains(t, status, " noted=2 ")
	assert.Empty(t, second.next())
	assert.Equal(t, statePending, second.task(pendingRef).State)

	// aven lists each noted task as open, but the new run holds them.
	f.aven("APP-0009", &stubTask{})

	untriaged := second.cmd("untriaged")
	assert.Contains(t, untriaged, "APP-0009")
	assert.NotContains(t, untriaged, notedRef)
	assert.NotContains(t, untriaged, otherRef)
}

func TestForceLeavesUnfinishedTasks(t *testing.T) {
	t.Parallel()

	k := newFixture(t).newTakeover()
	assert.NotContains(t, k.second.init("--force"), "moved")
	assert.Empty(t, k.second.state().Tasks)
	assert.Empty(t, k.second.state().Replaces)
	assert.Empty(t, k.second.status("earlier run"))
	assert.Equal(t, k.text, k.first.stateText())

	for _, ref := range []string{inflightRef, approvedRef} {
		assert.True(t, has(k.first.taskDir(ref), taskFile), ref)
	}

	// The new run treats the work of those tasks as leftover work.
	k.second.triage(row(inflightRef))
	assert.Contains(t, k.second.refused("next"), "a run resumes only its own work")
}

func TestInitMovesNoTaskWhileEarlierRunLands(t *testing.T) {
	t.Parallel()

	k := newFixture(t).newTakeover()

	// A landing holds the landing lock of its run.
	unlock, err := runs.Lock(filepath.Join(k.first.run, landLock))
	require.NoError(t, err)

	defer unlock()

	assert.Contains(t, k.second.refused("init", "--run", k.second.run),
		"a landing of the run at "+k.first.run+" is running")
	k.assertKept()

	unlock()
	k.second.init()
	k.assertMoved()
}

func TestFailedMoveChangesNoRun(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// block keeps init from one step, and it returns the function that
		// ends that.
		block func(k *takeover) func()

		// cause is a part of the error that names the step.
		cause string
	}{
		// The move of a directory into another directory fails when the user
		// cannot write the directory. Init moves the directory of the
		// inflight task first.
		"a task directory that init cannot move": {
			block: func(k *takeover) func() { return k.first.refuseWrites(k.first.taskDir(approvedRef)) },
			cause: "moving the directory of " + approvedRef,
		},
		// Init writes a new file in the directory of the records.
		"a record that init cannot write": {
			block: func(k *takeover) func() { return k.first.refuseWrites(k.first.runsDir()) },
			cause: "init cannot record the run in",
		},
		// Init saves the state of the first run last, after it records the
		// new run. Its lock files exist, so only the save needs a new file.
		"a state file that init cannot save": {
			block: func(k *takeover) func() {
				k.first.write("", k.first.run, landLock)

				return k.first.refuseWrites(k.first.run)
			},
			cause: "writing " + stateFile,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			k := newFixture(t).newTakeover()
			restore := tc.block(k)
			err := k.second.refused("init", "--run", k.second.run)

			restore()
			assert.Contains(t, err, "init cannot move the unfinished tasks of the run at "+k.first.run)
			assert.Contains(t, err, tc.cause)
			assert.Contains(t, err, "permission denied")
			assert.Contains(t, err, "Those tasks stay in that run.")
			assert.Contains(t, err, "run init again, or pass --force")
			assert.NotContains(t, err, "cannot record that run again")
			k.assertKept()
		})
	}
}

func TestInitNamesCommandThatRestoresRecord(t *testing.T) {
	t.Parallel()

	// The paths hold a space, a quote, and a command substitution, and the
	// shell command of the error still writes the record.
	f := newFixture(t)
	odd := filepath.Join(f.tmp, "a b'$(c)")
	require.NoError(t, os.MkdirAll(filepath.Join(odd, "runs"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(odd, "runs"), filepath.Join(f.tmp, "runs")))

	f.env[runs.Dir] = filepath.Join(odd, "runs")

	k := f.newTakeover()
	require.NoError(t, os.Rename(k.first.run, filepath.Join(odd, "first")))

	k.first.run = filepath.Join(odd, "first")
	k.first.encode(runs.Record{Repo: f.repo, Run: k.first.run, Host: recordedHost(t)}, f.record())

	record := filepath.Join(odd, "runs", skillName, filepath.Base(f.record()))

	// The save of the first run waits at a pipe that takes the place of its
	// temporary file. Init has recorded the new run by then. So the test can
	// refuse every later write before the save continues. The process ID in
	// the name of that file is the ID of the shell, which becomes init.
	cmd := f.sessionRun("second", "second").command("init", "--run", k.second.run)
	cmd.Args = append([]string{
		"sh", "-c", `mkfifo "$PIPE_DIR/` + stateFile + `.$$.tmp" && exec "$TEST_BINARY" "$@"`,
	}, cmd.Args...)
	cmd.Path = "/bin/sh"
	cmd.Env = append(cmd.Env, "PIPE_DIR="+k.first.run)

	k.first.write("", k.first.run, landLock)

	init := f.startBuilt(cmd)

	f.waitFor("init did not record the new run", func() bool {
		return strings.Contains(f.read(f.record()), k.second.run)
	})

	pipes, err := filepath.Glob(filepath.Join(k.first.run, stateFile+".*.tmp"))
	require.NoError(t, err)
	require.Len(t, pipes, 1)

	restoreRun, restoreRecords := f.refuseWrites(k.first.run), f.refuseWrites(f.runsDir())

	// The open does not wait for init, and the save continues with it.
	pipe, err := os.OpenFile(pipes[0], os.O_RDONLY|syscall.O_NONBLOCK, 0)
	require.NoError(t, err)

	out := init.wait()

	require.NoError(t, pipe.Close())
	restoreRun()
	restoreRecords()
	require.NoError(t, os.Remove(pipes[0]))

	require.Equal(t, 1, out.status, out.stdout+out.stderr)
	assert.Contains(t, out.stderr, "init cannot move the unfinished tasks of the run at "+k.first.run)
	assert.Contains(t, out.stderr, "writing "+stateFile)
	assert.Contains(t, out.stderr, "Init also cannot record that run again in "+record+" (")

	// The record names the directory that init removed, until the caller runs
	// the command of the error.
	assert.False(t, has(k.second.run))
	assert.Contains(t, k.second.refused("status"),
		record+" names the run at "+k.second.run+", which holds no state.json")

	command := regexp.MustCompile(`so run (printf .+?) before init\.`).FindStringSubmatch(out.stderr)
	require.NotNil(t, command, out.stderr)

	shell := exec.CommandContext(t.Context(), "/bin/sh", "-c", command[1])
	shell.Dir = f.repo
	require.NoError(t, shell.Run())
	k.assertKept()

	k.second.init()
	k.assertMoved()
}

// recordedHost returns the name of the host, as a record holds it.
func recordedHost(t *testing.T) string {
	t.Helper()

	name, err := os.Hostname()
	require.NoError(t, err)

	return name
}

// startBuilt starts a command that the test built. The test kills it at the
// end when it still runs.
func (f *fixture) startBuilt(cmd *exec.Cmd) *started {
	f.t.Helper()

	s := &started{Cmd: cmd, t: f.t}
	s.Stdout, s.Stderr = &s.stdout, &s.stderr
	require.NoError(f.t, s.Start())
	f.t.Cleanup(func() { _ = s.Process.Kill() }) //nolint:errcheck // the command can have ended

	return s
}

func TestEachCommandNamesSkillChangeBeforeItsAction(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--target", targetPR)
	s := l.in("first")
	s.follows()
	s.changeSkill("SKILL.md")

	const runNext = "Run aven-ultra close next, which"

	agent := l.one(l.cmd("args", ref)).agent
	other := l.transcript(launch.AgentInput{Prompt: "another agent"}, "")
	limit := l.transcript(agent, limitText)

	want := ""

	// A compaction can drop the text that the session read after the first
	// line, so each later line repeats the instruction.
	check := func(action string, args ...string) {
		version, got := s.rereads(s.call(args...))
		if want == "" {
			want = version
		}

		assert.Equal(t, want, version, args)
		assert.True(t, strings.HasPrefix(got, action), "%v: %s", args, got)
	}

	check("End the turn", "status")
	check("End the turn", "step", ref, other)
	check(runNext, "triage", l.rows(row(otherRef)))
	check("Start one agent per object", "next")
	check("No task started.", "next")
	check("Do not start an agent", "step", ref, limit)
	check("Do not start an agent", "next")
	check("Start one agent per object", "next", "--usage-reset")
	check("Start the agent", "step", ref)
	check(runNext, "land", ref)
	check("Tell the user that", "opened", ref, pullURL)

	l.git(l.repo, "fetch", "-q", l.clone(), headRefs+prHead)
	l.git(l.repo, "merge", "-q", "--ff-only", "FETCH_HEAD")
	check("Run aven-ultra close next, because", "merged", ref)
}

func TestLandingNamesSkillChangeDuringItsCheck(t *testing.T) {
	t.Parallel()

	// The landing reads the state of the run before the switch, so its
	// ACTION line is the first output that can name the change.
	l := newLanding(t, "exit 0", "--check", `echo "Another line." >>"$SKILL_TEXT"`)
	l.env["SKILL_TEXT"] = l.skillFile("SKILL.md")

	text := l.read(l.skillFile("SKILL.md"))
	s := l.in("first")
	s.follows()

	out := s.land()
	s.rereads(out.output)
	l.assertLanded(out)

	// The session follows the later text, so a switch back also sends it to
	// the file.
	l.write(text, l.skillFile("SKILL.md"))
	s.rereads(s.call("status"))
}

func TestSkillChangeReachesCallerWithoutWritableState(t *testing.T) {
	t.Parallel()

	first := newFixture(t).in("first")
	first.init()
	first.triage(row(ref))
	first.changeSkill("SKILL.md")
	first.refuseWrites(first.run)
	first.rereads(first.call("status"))

	// The state does not hold a record for the second session, so the
	// command does not know of a change.
	first.in("second").follows()
}

func TestSkillChangeCountsOnlyText(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		file string
		want bool
	}{
		"SKILL.md":         {file: "SKILL.md", want: true},
		"a reference file": {file: "references/landing.md", want: true},
		"another file":     {file: "scripts/tool.sh"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t).in("first")
			f.write("A file.\n", f.skillFile("scripts/tool.sh"))

			// Init records the version of its session.
			f.init()
			f.changeSkill(tc.file)

			if tc.want {
				f.rereads(f.call("status"))
			} else {
				f.follows()
			}
		})
	}
}

func TestEachSkillChangeNamesItsVersion(t *testing.T) {
	t.Parallel()

	f := newFixture(t).in("first")
	f.init()

	versions := []string{f.state().Loaded["first"]}
	require.NotEmpty(t, versions[0])

	for range 2 {
		f.changeSkill("SKILL.md")

		version, _ := f.rereads(f.call("status"))
		assert.NotContains(t, versions, version)

		versions = append(versions, version)
	}
}

func TestEachSessionHasItsOwnVersion(t *testing.T) {
	t.Parallel()

	first := newFixture(t).in("first")
	first.init()
	first.triage(row(ref))
	first.changeSkill("SKILL.md")

	// The second session loaded the installed version. The status command
	// records that version and does not claim the run, so a switch between
	// it and the next command still shows.
	second := first.in("second")
	second.follows()
	assert.Equal(t, "first", first.state().Session)

	first.changeSkill("SKILL.md")
	second.rereads(second.call("status"))
	first.rereads(first.call("status"))
}

func TestNewRunKeepsVersionsOfEarlierRun(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		state string
		flags []string

		// changed says that the skill changes before the second session
		// starts, so init moves the task.
		changed bool
	}{
		"a run that has ended":                  {state: stateLanded},
		"a run that init replaces with --force": {state: statePending, flags: []string{"--force"}},
		"a run whose tasks init moves":          {state: statePending, changed: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			first, second := f.sessionRun("first", "first"), f.sessionRun("second", "second")
			first.configuredTask(tc.state)

			if tc.changed {
				f.changeSkill("references/landing.md")
			}

			second.follows()
			f.changeSkill("SKILL.md")
			second.init(tc.flags...)

			st := second.state()
			assert.Equal(t, tc.changed, st.Tasks[ref] != nil)
			assert.Contains(t, st.Loaded, "first")
			assert.Contains(t, st.Loaded, "second")
			assert.Len(t, st.Loaded, 2)
			second.rereads(second.call("status"))
		})
	}
}

func TestCommandOutsideSessionNamesNoSkillChange(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	f.triage(row(ref))
	f.changeSkill("SKILL.md")
	f.follows()
	assert.Empty(t, f.state().Loaded)
}

func TestRunWithoutLoadedVersionsRecordsVersion(t *testing.T) {
	t.Parallel()

	f := newFixture(t).in("first")
	f.init()
	f.triage(row(ref))
	f.dropKeys("loaded")
	f.follows()
	f.changeSkill("SKILL.md")
	f.rereads(f.call("status"))
}
