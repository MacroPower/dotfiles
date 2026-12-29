package closer

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// subject is the commit message of the task of a [landingFixture], and
	// prHead is the pull request branch that a landing names from it.
	subject = "feat: add a file"
	prHead  = "feat/add-a-file"

	// changedFile is the file that the task changes.
	changedFile = "a.txt"

	// cause is what stopEngine prints.
	cause = "the step killed the engine"
)

// These shell commands are steps of a landing, or commands of its health
// check. The variables name files of the test.
const (
	// healthCommand fails while the engine file is missing. The file stands
	// in for a service that the check and the commit hook require.
	healthCommand = `test -e "$ENGINE" || { echo no engine; exit 1; }`

	// stopEngine stops the service, prints the cause, and fails.
	stopEngine = `rm "$ENGINE"; echo "` + cause + `"; exit 1`

	// recordRun passes and records that it ran.
	recordRun = `touch "$RAN"`

	// hangs prints a line and waits for a process that it starts. PROCESS
	// gets the ID of that process.
	hangs = `echo "the step waits for the engine"; sh -c 'echo $$ >"$PROCESS"; exec sleep ` + hang + `'`

	// stubborn hangs, and its processes ignore SIGINT. After SIGTERM, its
	// first process creates the file STOPPED and ends. That process waits
	// for a second process, which ignores SIGTERM as well. PROCESS gets the
	// ID of the second process.
	stubborn = `trap "" INT; trap 'touch "$STOPPED"; exit 1' TERM; (trap "" TERM; exec sleep ` + hang + `) &
echo $! >"$PROCESS"; wait`

	// managed and outlasting run the steps of [hangingStep].
	managed    = `env -u ` + commandEnv + ` ` + stepEnv + `=` + stepManager + ` "$TEST_BINARY"`
	outlasting = `exec env -u ` + commandEnv + ` ` + stepEnv + `=` + stepOutlasts + ` "$TEST_BINARY"`

	// holds records that it ran, and it passes after the test removes the
	// record. A landing with this check holds the landing lock until then.
	holdStep = `touch "$RAN"; while test -e "$RAN"; do sleep 0.05; done`
)

// resultLine matches the RESULT line of a landing.
var resultLine = regexp.MustCompile(`(?m)^RESULT .*$`)

// landingFixture is a run with one task that is ready to land. Create one
// with [newLanding].
type landingFixture struct {
	*fixture

	// wt is the worktree of the task.
	wt string

	// engine, ran, and process are the files of the steps.
	engine  string
	ran     string
	process string
}

// newLanding returns a run whose task holds one commit on its branch. The
// flags go to init. hook is the pre-commit hook of the repository. Only a
// landing commits with the hooks on.
func newLanding(t *testing.T, hook string, flags ...string) *landingFixture {
	t.Helper()

	return newGitFixture(t).ready(hook, flags...)
}

// ready starts the run of [newLanding] on the repository of the fixture. A
// test can commit files or switch the branch first.
func (f *fixture) ready(hook string, flags ...string) *landingFixture {
	f.t.Helper()

	l := &landingFixture{
		fixture: f,
		engine:  filepath.Join(f.tmp, "engine"),
		ran:     filepath.Join(f.tmp, "ran"),
		process: filepath.Join(f.tmp, "process"),
	}
	f.env["ENGINE"], f.env["RAN"], f.env["PROCESS"] = l.engine, l.ran, l.process
	f.env["STOPPED"], f.env["INTERRUPTED"] = filepath.Join(f.tmp, "stopped"), filepath.Join(f.tmp, "interrupted")

	l.wt = f.running(flags...).Task.Worktree
	f.commitFile(l.wt, changedFile, "a\n", "wip")
	f.write(subject+"\n", f.taskDir(ref), "msg.txt")
	l.hook(hook)

	return l
}

// hook sets the pre-commit hook of the repository.
func (f *fixture) hook(command string) {
	f.t.Helper()

	file := f.write("#!/bin/sh\n"+command+"\n", f.repo, ".git", "hooks", "pre-commit")
	require.NoError(f.t, os.Chmod(file, 0o755))
}

// landed is what a land command wrote.
type landed struct {
	t *testing.T

	output

	// lines holds the lines of stdout.
	lines []string
}

// newLanded returns what a land command wrote. Each line of stdout must
// follow the order of the package doc.
func (f *fixture) newLanded(out output) *landed {
	f.t.Helper()

	return &landed{t: f.t, output: out, lines: strings.Split(strings.TrimSuffix(out.stdout, "\n"), "\n")}
}

// land lands the task ref.
func (f *fixture) land(flags ...string) *landed {
	f.t.Helper()

	return f.newLanded(f.exec(append([]string{"land", ref}, flags...)...))
}

// result returns the RESULT line without its first word and its ref, such as
// "CHECKFAIL" or "OK 1234567 feat: add a file".
func (l *landed) result() string {
	l.t.Helper()

	found := resultLine.FindAllString(l.stdout, -1)
	require.Len(l.t, found, 1, l.stdout+l.stderr)

	return strings.TrimPrefix(found[0], "RESULT "+ref+" ")
}

// at returns the index of the RESULT line.
func (l *landed) at() int {
	l.t.Helper()

	n := slices.IndexFunc(l.lines, func(line string) bool { return strings.HasPrefix(line, "RESULT ") })
	require.Positive(l.t, n, l.stdout+l.stderr)

	return n
}

// action returns the ACTION line, which comes right before the RESULT line.
func (l *landed) action() string {
	l.t.Helper()

	text, ok := strings.CutPrefix(l.lines[l.at()-1], "ACTION ")
	require.True(l.t, ok, l.stdout)

	return text
}

// detail returns the lines that a failed landing prints before its TIMES
// line and its ACTION line.
func (l *landed) detail() []string {
	l.t.Helper()

	return slices.DeleteFunc(slices.Clone(l.lines[:l.at()-1]), func(line string) bool {
		return strings.HasPrefix(line, "TIMES ")
	})
}

// after returns the text that follows the RESULT line, such as the list of
// agents of --next.
func (l *landed) after() string {
	l.t.Helper()

	return strings.Join(l.lines[l.at()+1:], "\n")
}

// failedCommand is the report of a command that failed at the end of a
// landing.
type failedCommand struct {
	command string

	// err is the output of the command.
	err string

	// left says what the command left.
	left string
}

// failures returns the reports of failed commands, which a landing prints
// first. Each report starts with the line "COMMAND failed:", and its last
// line starts with what the landing did with the task.
func (l *landed) failures() []failedCommand {
	l.t.Helper()

	var found []failedCommand

	for rest := l.lines; strings.HasSuffix(rest[0], " failed:"); {
		end := slices.IndexFunc(rest, func(line string) bool {
			return strings.HasPrefix(line, "The task landed") ||
				strings.HasPrefix(line, "The landing proposed the task")
		})
		require.Positive(l.t, end, l.stdout)

		found = append(found, failedCommand{
			command: strings.TrimSuffix(rest[0], " failed:"), err: strings.Join(rest[1:end], "\n"), left: rest[end],
		})
		rest = rest[end+1:]
	}

	return found
}

// assertFailed checks that a landing failed with a result and left the base
// branch and the main checkout alone. The ACTION line and the RESULT line
// come last.
func (f *fixture) assertFailed(l *landed, code string) {
	f.t.Helper()
	require.Equal(f.t, failedStatus, l.status, l.stdout+l.stderr)
	assert.Equal(f.t, code, l.result())
	assert.Equal(f.t, len(l.lines)-1, l.at(), l.stdout)
	assert.NotEmpty(f.t, l.action())
	assert.Equal(f.t, "init", f.git(f.repo, "log", "--format=%s"))
	assert.Empty(f.t, f.git(f.repo, "status", "--porcelain"))
}

// assertLanded checks that a landing committed the task. The landing
// fetched the task branch into the main checkout for the squash, and it
// deleted that ref after the commit.
func (f *fixture) assertLanded(l *landed) {
	f.t.Helper()
	require.Zero(f.t, l.status, l.stdout+l.stderr)
	assert.True(f.t, strings.HasPrefix(l.result(), "OK "), l.stdout)
	assert.NotEmpty(f.t, l.action())
	assert.Equal(f.t, subject, f.git(f.repo, "log", "-1", "--format=%s"))
	assert.Empty(f.t, f.git(f.repo, "for-each-ref", "refs/ultraclose"))
	assert.Equal(f.t, stateLanded, f.task(ref).State)
}

// addScratch fills the scratch directory of the task ref, and it returns
// that directory. One file lies in a read-only directory, as in the module
// cache of Go.
func (f *fixture) addScratch() string {
	f.t.Helper()

	scratch := filepath.Join(f.taskDir(ref), "scratch")
	f.write("module m\n", scratch, "cache", "go.mod")
	require.NoError(f.t, os.Chmod(filepath.Join(scratch, "cache"), 0o555))

	return scratch
}

// assertScratchDeleted checks that a command deleted only the scratch
// directory of the task.
func (f *fixture) assertScratchDeleted(scratch string) {
	f.t.Helper()
	assert.False(f.t, has(scratch))
	assert.True(f.t, has(f.taskDir(ref), "task.md"))
}

// removeInPart keeps git from a full removal of the worktree of the task.
// The worktree gets a read-only directory that git ignores, with one file
// in it. git worktree remove --force then deletes its record of the
// worktree, and it fails on the file.
func (l *landingFixture) removeInPart() {
	l.t.Helper()

	// The worktree reads the exclude file of the work clone.
	l.write("ro/\n", l.clone(), "info", "exclude")
	l.write("x\n", l.wt, "ro", "f")
	l.refuseWrites(filepath.Join(l.wt, "ro"))
}

// started is a command that runs in the background.
type started struct {
	*exec.Cmd

	t      *testing.T
	stdout bytes.Buffer
	stderr bytes.Buffer
}

// start starts a command of the program. The test kills it at the end when
// it still runs.
func (f *fixture) start(args ...string) *started {
	f.t.Helper()

	s := &started{Cmd: f.command(args...), t: f.t}
	s.Stdout, s.Stderr = &s.stdout, &s.stderr
	require.NoError(f.t, s.Start())
	f.t.Cleanup(func() { _ = s.Process.Kill() }) //nolint:errcheck // the command can have ended

	return s
}

// signal sends a signal to the command.
func (s *started) signal(sig syscall.Signal) {
	s.t.Helper()
	require.NoError(s.t, s.Process.Signal(sig))
}

// wait waits for the end of the command. The status is 128 plus the number
// of the signal when a signal ended the command, as in a shell.
func (s *started) wait() output {
	s.t.Helper()

	_ = s.Wait() //nolint:errcheck // the status says how the command ended

	status := s.ProcessState.ExitCode()
	if state, ok := s.ProcessState.Sys().(syscall.WaitStatus); ok && state.Signaled() {
		status = 128 + int(state.Signal())
	}

	return output{stdout: s.stdout.String(), stderr: s.stderr.String(), status: status}
}

// waitFor waits until a condition holds.
func (f *fixture) waitFor(what string, done func() bool) {
	f.t.Helper()
	require.Eventually(f.t, done, time.Minute, 20*time.Millisecond, what)
}

// hung waits until a step that hangs recorded its process, and it returns
// the ID of the process.
func (l *landingFixture) hung() int {
	l.t.Helper()

	var id int

	l.waitFor("the step did not start", func() bool {
		data, err := os.ReadFile(l.process)
		if err != nil || !bytes.HasSuffix(data, []byte("\n")) {
			return false
		}

		id, err = strconv.Atoi(strings.TrimSpace(string(data)))

		return err == nil
	})

	return id
}

// assertEnded checks that a process of a step ended with the step. A
// process that ended keeps its ID until its parent reads its exit status, so
// the function waits for the ID to leave. It kills a process that still
// runs.
func (l *landingFixture) assertEnded(process int) {
	l.t.Helper()

	ended := assert.Eventually(l.t, func() bool {
		return syscall.Kill(process, 0) != nil
	}, 10*time.Second, 20*time.Millisecond, "the process %d of the step still runs", process)
	if !ended {
		_ = syscall.Kill(process, syscall.SIGKILL) //nolint:errcheck // the process can have ended
	}
}

// landHung lands the task whose step hangs, and it returns the landing after
// the landing stopped the step at its step timeout. It also returns that
// timeout in seconds.
//
// On a loaded host, the step might still be starting when the timeout ends,
// and the landing then does not show how it stops a step that hangs. So the
// function tries longer step timeouts until the step recorded its process in
// the first half of the timeout.
func (l *landingFixture) landHung() (*landed, int) {
	l.t.Helper()

	for _, limit := range []int{1, 4, 20} {
		require.NoError(l.t, os.RemoveAll(l.process))
		l.cmd("config", "--step-timeout", strconv.Itoa(limit))

		began := time.Now()
		landing := l.start("land", ref)
		half := time.Duration(limit) * time.Second / 2
		early := false

		for !early && time.Since(began) < half {
			early = has(l.process)

			time.Sleep(10 * time.Millisecond)
		}

		out := l.newLanded(landing.wait())
		if early {
			return out, limit
		}
	}

	require.Fail(l.t, "the step did not hang in the first half of a step timeout")

	return nil, 0
}

// landTwice lands the task with two commands that run at the same time. The
// run must have the check holdStep. The first command holds the landing lock
// while its check runs, and the second command, which has the --next flag
// and runs in the session "queued", starts in that time. The check passes
// after the second command set the task to approved. So the second command
// takes the lock after the first landing ends.
func (l *landingFixture) landTwice() (*landed, *landed) {
	l.t.Helper()

	first := l.start("land", ref)

	l.waitFor("the check of the first command did not start", func() bool { return has(l.ran) })

	second := l.in("queued").start("land", ref, "--next")

	// A landing saves the state of the run when it sets its task to
	// approved, and the state then records its session.
	l.waitFor("the second command did not set the task to approved", func() bool {
		return l.state().Session == "queued"
	})
	require.NoError(l.t, os.Remove(l.ran))

	return l.newLanded(first.wait()), l.newLanded(second.wait())
}

func TestLandingCommitsTask(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--check", recordRun)
	scratch := l.addScratch()
	clone := l.clone()

	out := l.land()
	l.assertLanded(out)
	assert.True(t, has(l.ran))
	assert.Regexp(t, `^TIMES check=\ds commit=\ds$`, out.lines[0])
	assert.Equal(t, "Run aven-ultra close next, which starts each task that this landing lets start.", out.action())
	assert.Equal(t, "OK "+l.git(l.repo, "log", "-1", "--format=%h %s"), out.result())
	assert.Equal(t, []string{"main"}, l.branches(clone))
	assert.False(t, has(l.wt))
	assert.Equal(t, []string{ref + " active", ref + " done"}, l.edits())
	l.assertScratchDeleted(scratch)
}

func TestLandingStopsStepThatHangs(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		step  string
		grace string
	}{
		"a step that ends after SIGINT":           {step: hangs},
		"a manager of its own process group":      {step: managed},
		"a step that outlasts SIGINT and SIGTERM": {step: stubborn, grace: "300ms"},
		"a step that outlasts SIGINT":             {step: outlasting, grace: "300ms"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0", "--check", tc.step)
			l.env[graceEnv] = tc.grace

			out, limit := l.landHung()
			l.assertEnded(l.hung())
			l.assertFailed(out, codeCheckTimeout)
			assert.Contains(t, out.stdout, fmt.Sprintf("the check ran longer than the step timeout of %ds", limit))

			// SIGTERM comes only to a step that keeps running after SIGINT.
			assert.Equal(t, tc.step == stubborn, has(l.tmp, "stopped"))
			assert.Equal(t, tc.step == outlasting, has(l.tmp, "interrupted"))
		})
	}
}
