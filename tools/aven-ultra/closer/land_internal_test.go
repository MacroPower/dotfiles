package closer

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
)

const (
	// thenNext ends the action of a landing without --next.
	thenNext = "Run aven-ultra close next, which starts each task that this landing lets start."

	// stillOpen is the repair of an aven task that aven did not close.
	stillOpen = "The aven task is still open, because its aven command failed. Run aven edit " + ref +
		" --status done. "

	// passesLater is a step that hangs until the test creates the file RAN.
	passesLater = `test -e "$RAN" || { ` + hangs + `; }`

	// outlastsInterrupt is a step that records each SIGINT and that ends
	// only after the test creates the file RAN.
	outlastsInterrupt = `trap 'touch "$INTERRUPTED"' INT; echo $$ >"$PROCESS"
until test -e "$RAN"; do sleep 0.05; done`
)

// afterRef is the row of a task that waits for the task ref.
func afterRef() map[string]any {
	return map[string]any{"after": []string{ref}}
}

// landMerged lands the task. Both outputs go to one text, as in a background
// Bash call.
func (l *landingFixture) landMerged(flags ...string) *landed {
	l.t.Helper()

	var text bytes.Buffer

	cmd := l.command(append([]string{"land", ref}, flags...)...)
	cmd.Stdout, cmd.Stderr = &text, &text

	_ = cmd.Run() //nolint:errcheck // the status says how the command ended

	return l.newLanded(output{stdout: text.String(), status: cmd.ProcessState.ExitCode()})
}

// stepLog returns the path of the log of a step.
func (f *fixture) stepLog(step string) string {
	return filepath.Join(f.run, logsDir, ref+"."+step+".log")
}

// lastLanding returns the last landing that the run records.
func (l *landingFixture) lastLanding() landingRecord {
	l.t.Helper()

	found := l.state().Landings
	require.NotEmpty(l.t, found)

	return found[len(found)-1]
}

// times returns the TIMES line, which comes right before the ACTION line.
func (l *landed) times() string {
	l.t.Helper()
	require.Greater(l.t, l.at(), 1, l.stdout)

	return l.lines[l.at()-2]
}

// worktreeRepair returns the repair of a worktree that git did not remove.
func (l *landingFixture) worktreeRepair() string {
	l.t.Helper()

	return "git did not remove the worktree " + l.wt + ". Repair the cause that the error of git names, and run git" +
		" worktree remove --force " + l.wt + " again in the clone " + l.clone() + ". When git then answers that " + l.wt +
		" is not a working tree, delete the directory with rm -rf " + l.wt + ". "
}

// branchRepair returns the repair of a branch that git did not delete.
func (l *landingFixture) branchRepair(first string) string {
	l.t.Helper()

	return "git did not delete the branch task/" + ref + ". " + first + ", and then run git branch -q -D task/" + ref +
		" in the clone " + l.clone() + ". "
}

const (
	// removeFirst and repairFirst open the repair of a branch.
	removeFirst = "Remove the worktree first, because it keeps the branch"
	repairFirst = "Repair the cause that the error of git names"
)

func TestFailedLandingReportsItsStep(t *testing.T) {
	t.Parallel()

	const down = "no engine"

	tests := map[string]struct {
		check string
		hook  string
		want  string

		// line is a line of the output.
		line string

		// step names the step before a failed health command.
		step string

		// steps holds the timed steps that ran.
		steps []string

		// down says that the service is down before the landing.
		down      bool
		noMessage bool
	}{
		"a failed check": {
			check: "echo 'test: FAIL'; exit 1", hook: "exit 0",
			want: codeCheckFail, line: "test: FAIL", steps: []string{stepCheck},
		},
		"a failed commit hook": {
			check: recordRun, hook: "echo 'lint: FAIL'; exit 1",
			want: codeCommitFail, line: "lint: FAIL", steps: []string{stepCheck, stepCommit},
		},
		"the service stops during the check": {
			check: stopEngine, hook: "exit 0",
			want: codeHealthFail, line: down, step: stepCheck, steps: []string{stepCheck},
		},
		"the service stops during the commit": {
			check: recordRun, hook: stopEngine,
			want: codeHealthFail, line: down, step: stepCommit, steps: []string{stepCheck, stepCommit},
		},
		"the service is down before the merge": {
			check: recordRun, hook: "exit 0", down: true,
			want: codeHealthFail, line: "the health command failed before the merge",
		},
		"no commit message": {check: recordRun, hook: "exit 0", noMessage: true, want: codeNoMessage},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, tc.hook, "--check", tc.check, "--health", healthCommand)
			scratch := l.write("x\n", l.taskDir(ref), scratchDir, "probe")

			if !tc.down {
				l.write("", l.engine)
			}

			if tc.noMessage {
				require.NoError(t, os.Remove(filepath.Join(l.taskDir(ref), "msg.txt")))
			}

			out := l.land()
			l.assertFailed(out, tc.want)
			assert.True(t, has(scratch))
			assert.Equal(t, tc.want == codeHealthFail, slices.Contains(out.detail(), down), out.stdout)

			if tc.line != "" {
				assert.Contains(t, out.detail(), tc.line)
			}

			if tc.step != "" {
				// The log of the step shows whether the step stopped the service.
				log := l.stepLog(tc.step)
				assert.Contains(t, out.detail(), "the health command failed after the "+tc.step+" failed, see "+log)
				assert.Contains(t, l.read(log), cause)
			}

			if len(tc.steps) == 0 {
				assert.NotContains(t, out.stdout, "TIMES")
				assert.Empty(t, l.state().Landings)
				assert.False(t, has(l.ran))

				return
			}

			require.Len(t, l.state().Landings, 1)

			entry := l.lastLanding()
			assert.Equal(t, ref+" "+tc.want, entry.Ref+" "+entry.Result)
			assert.Equal(t, tc.steps, slices.Sorted(maps.Keys(entry.Times)))
			assert.Regexp(t, "^TIMES "+strings.Join(tc.steps, `=\S+ `)+`=\S+$`, out.times())
		})
	}
}

func TestApprovedTaskLandsAfterRepair(t *testing.T) {
	t.Parallel()

	// The first check passes and stops the service, so the hook cannot run.
	l := newLanding(t, healthCommand,
		"--check", `test -e "$RAN" || { touch "$RAN"; rm "$ENGINE"; }`, "--health", healthCommand)
	l.write("", l.engine)

	out := l.land()
	l.assertFailed(out, codeHealthFail)
	assert.Contains(t, out.stdout, "after the commit failed")
	assert.Equal(t, stateApproved, l.task(ref).State)

	l.write("", l.engine)
	l.assertLanded(l.land())
}

func TestLandingReadsConfigOfRun(t *testing.T) {
	t.Parallel()

	// The service is down in each case.
	tests := map[string]struct {
		change func(l *landingFixture)
		want   string
		flags  []string
	}{
		"config sets a health command": {
			change: func(l *landingFixture) { l.cmd("config", "--health", healthCommand) },
			want:   codeHealthFail,
		},
		"config removes the health command": {
			flags:  []string{"--health", healthCommand},
			change: func(l *landingFixture) { l.cmd("config", "--health", "") },
		},
		"a state file without the keys of the health command and the step timeout": {
			flags:  []string{"--check", recordRun},
			change: func(l *landingFixture) { l.dropKeys("config.health", "config.stepTimeout") },
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0", tc.flags...)
			tc.change(l)

			if tc.want != "" {
				l.assertFailed(l.land(), tc.want)
			} else {
				l.assertLanded(l.land())
			}
		})
	}
}

func TestLandingStartsNextTasks(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// other holds the fields of the second task, or nil for a run
		// without one.
		other map[string]any
		model string
		flags []string
	}{
		"a task that waits for the slot": {flags: []string{"--limit", "1"}, other: map[string]any{}},
		"a task that waits for a file of the landed task": {
			other: map[string]any{"files": []string{changedFile}},
		},
		"a task that waits for the landed task": {other: afterRef()},
		"a task of a run with a model": {
			flags: []string{
				"--model",
				"implementer=fable",
				"--model",
				"default=opus",
			},
			other: afterRef(),
			model: "fable",
		},
		"no pending task": {},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0", tc.flags...)
			want := map[string]string{ref: stateLanded}

			if tc.other != nil {
				l.addOther(tc.other)

				want[otherRef] = stateInflight
			}

			assert.Empty(t, l.next())

			out := l.land("--next")
			l.assertLanded(out)
			assert.Equal(t, want, l.states())

			started := l.launches(out.after())
			require.Len(t, started, len(want)-1)

			for _, one := range started {
				assert.Equal(t, otherRef, one.Task.Ref)
				assert.Equal(t, l.run, one.Run)
				assert.Equal(t, "impl "+otherRef, one.agent.Description)
				assert.Equal(t, tc.model, one.agent.Model)
				assert.True(t, has(one.Task.Worktree, ".git"))
				assert.True(t, has(one.Task.Dir, taskFile))
			}
		})
	}
}

func TestLandingStartsNoTask(t *testing.T) {
	t.Parallel()

	// A next command can start the second task after each landing.
	tests := map[string]struct {
		check string
		want  string
		flags []string
	}{
		"a landing without --next":     {check: "exit 0"},
		"a failed landing with --next": {check: "exit 1", flags: []string{"--next"}, want: codeCheckFail},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0", "--check", tc.check)
			l.addOther(nil)

			out := l.land(tc.flags...)
			if tc.want != "" {
				l.assertFailed(out, tc.want)
			} else {
				l.assertLanded(out)
				assert.Empty(t, out.after())
			}

			assert.Equal(t, statePending, l.task(otherRef).State)
			assert.Equal(t, []string{otherRef}, l.next())
		})
	}
}

func TestLandingStartsNoTaskDuringUsageLimit(t *testing.T) {
	t.Parallel()

	const stopped = "APP-0003"

	l := newLanding(t, "exit 0", "--limit", "2")
	l.triage(row(stopped))

	found := l.launches(l.cmd("next"))
	require.Len(t, found, 1)
	require.Equal(t, stopped, found[0].Task.Ref)
	l.addOther(nil)
	l.ended(found[0].agent, nil, limitText)

	// The action keeps the caller from reading the empty list as a queue
	// without a task that can start.
	out := l.landMerged("--next")
	require.Zero(t, out.status, out.stdout)

	list, action, _ := strings.Cut(out.after(), "\n")
	assert.Equal(t, "[]", list)
	assert.True(
		t,
		strings.HasPrefix(action, "ACTION Do not start an agent, because a usage limit stopped an agent"),
		action,
	)
	assert.Equal(t, map[string]string{ref: stateLanded, stopped: stateInflight, otherRef: statePending}, l.states())
}

func TestFailedNextKeepsResultOfLanding(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		before func(l *landingFixture)
		after  func(l *landingFixture)
		want   []string
	}{
		"aven does not print the task": {
			before: func(l *landingFixture) { l.fail("context") },
			after:  func(l *landingFixture) { l.pass("context") },
			want:   []string{"aven-ultra: aven context " + otherRef + " failed"},
		},
		"an earlier run left the branch of the task": {
			before: func(l *landingFixture) { l.git(l.clone(), "branch", "task/"+otherRef) },
			after:  func(l *landingFixture) { l.git(l.clone(), "branch", "-D", "task/"+otherRef) },
			want: []string{
				otherRef + ": the branch task/" + otherRef + ", 0 commits ahead of main\n",
				"a run resumes only its own work",

				// The task of the landing has landed, so the refusal names next
				// and not the landing.
				"Then run aven-ultra close next",
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0")
			l.addOther(nil)
			tc.before(l)

			out := l.landMerged("--next")
			require.Equal(t, 1, out.status, out.stdout)
			assert.True(t, strings.HasPrefix(out.result(), "OK "), out.stdout)

			for _, want := range tc.want {
				assert.Contains(t, out.after(), want)
			}

			assert.Equal(t, subject, l.git(l.repo, "log", "-1", "--format=%s"))
			assert.Equal(t, map[string]string{ref: stateLanded, otherRef: statePending}, l.states())
			assert.Equal(t, codeOK, l.lastLanding().Result)

			tc.after(l)
			assert.Equal(t, []string{otherRef}, l.next())
		})
	}
}

func TestResultReachesOutputBeforeNext(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0")
	l.addOther(nil)

	l.env["WAITING"], l.env["RELEASE"] = filepath.Join(l.tmp, "waiting"), filepath.Join(l.tmp, "release")

	// git holds the start of the second task until the test creates the
	// release file.
	l.wrapGit(`if test "$1 $2" = "worktree add"; then
  touch "$WAITING"
  until test -e "$RELEASE"; do sleep 0.05; done
fi`)

	file, err := os.Create(filepath.Join(l.tmp, "output"))
	require.NoError(t, err)

	t.Cleanup(func() { require.NoError(t, file.Close()) })

	cmd := l.command("land", ref, "--next")
	cmd.Stdout, cmd.Stderr = file, file
	require.NoError(t, cmd.Start())
	l.waitFor("next did not start", func() bool { return has(l.env["WAITING"]) })

	before := l.newLanded(output{stdout: l.read(file.Name())})
	assert.True(t, strings.HasPrefix(before.result(), "OK "), before.stdout)
	assert.Empty(t, before.after())

	l.write("", l.env["RELEASE"])
	require.NoError(t, cmd.Wait())

	after := l.newLanded(output{stdout: l.read(file.Name())}).after()
	list, _, _ := strings.Cut(after, "\nACTION ")
	assert.Equal(t, []string{otherRef}, l.refsOf(list))
}

func TestLandingWithDirtyCheckoutAfterCommitLandsTask(t *testing.T) {
	t.Parallel()

	// The base branch holds the commit before the landing finds the file of
	// the hook.
	tests := map[string]struct {
		before func(l *landingFixture)
		repair func(l *landingFixture) string

		// failed holds the commands that fail after the commit.
		failed func(l *landingFixture) []string
		edits  []string
	}{
		"each command passes": {edits: []string{ref + " active", ref + " done"}},
		"aven does not close its task": {
			before: func(l *landingFixture) { l.fail("edit " + ref) },
			repair: func(*landingFixture) string { return stillOpen },
			failed: func(*landingFixture) []string { return []string{"aven edit " + ref + " --status done"} },
			edits:  []string{ref + " active"},
		},
		"git does not remove the worktree": {
			before: func(l *landingFixture) { l.git(l.clone(), "worktree", "lock", l.wt) },
			repair: func(l *landingFixture) string { return l.worktreeRepair() + l.branchRepair(removeFirst) },
			failed: func(l *landingFixture) []string {
				return []string{"git worktree remove --force " + l.wt, "git branch -q -D task/" + ref}
			},
			edits: []string{ref + " active", ref + " done"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "touch left.txt")
			scratch := l.addScratch()
			l.addOther(afterRef())

			repair, failed := "", []string(nil)

			if tc.before != nil {
				tc.before(l)

				repair, failed = tc.repair(l), tc.failed(l)
			}

			out := l.land("--next")
			require.Equal(t, failedStatus, out.status, out.stdout+out.stderr)
			assert.Equal(t, codePostDirty, out.result())
			assert.Empty(t, out.after())

			var commands []string

			for _, report := range out.failures() {
				commands = append(commands, report.command)
			}

			assert.Equal(t, failed, commands)

			// The output names the commit and the file after the reports.
			detail := out.detail()
			require.GreaterOrEqual(t, len(detail), 2)
			assert.Contains(t, detail[len(detail)-2], ref+" landed as "+l.git(l.repo, "log", "-1", "--format=%h %s"))
			assert.Equal(t, "?? left.txt", detail[len(detail)-1])
			assert.Regexp(t, `^TIMES commit=\S+$`, out.times())
			assert.Equal(
				t,
				"The task landed, and the main checkout "+l.repo+" then held a change that the commit did not"+
					" record. Stop landing, find the cause, and repair the checkout before the next landing. "+repair+
					"Then run aven-ultra close next, because this landing did not run it. Do not land the task again.",
				out.action(),
			)

			// The landing keeps the file for the caller.
			assert.Equal(t, "?? left.txt", l.git(l.repo, "status", "--porcelain"))
			assert.Equal(t, subject+"\ninit", l.git(l.repo, "log", "--format=%s"))
			assert.Equal(t, tc.edits, l.edits())
			assert.Equal(t, map[string]string{ref: stateLanded, otherRef: statePending}, l.states())
			assert.Equal(t, codePostDirty, l.lastLanding().Result)
			assert.Empty(t, l.task(ref).Failures)
			assert.Contains(t, l.refused("land", ref), ref+" is landed")
			l.assertScratchDeleted(scratch)

			if !slices.Contains(commands, "git worktree remove --force "+l.wt) {
				assert.False(t, has(l.wt))
				assert.Equal(t, []string{"main"}, l.branches(l.clone()))
			}

			assert.Equal(t, []string{otherRef}, l.next())
		})
	}
}

func TestLandingListsChangesAsGitPrintsThem(t *testing.T) {
	t.Parallel()

	const change = "echo changed >" + changedFile

	// The line of a change that is not staged starts with a space.
	tests := map[string]struct {
		before func(l *landingFixture)
		check  string
		hook   string
		want   string
	}{
		"a change of the main checkout": {
			hook: "exit 0", want: codeDirty,
			before: func(l *landingFixture) {
				l.commitFile(l.repo, changedFile, "b\n", "b")
				l.write("changed\n", l.repo, changedFile)
			},
		},
		"a change of the worktree": {
			hook: "exit 0", want: codeWorktreeDirty,
			before: func(l *landingFixture) { l.write("changed\n", l.wt, changedFile) },
		},
		"a change that the check makes":       {check: change, hook: "exit 0", want: codeWorktreeDirty},
		"a change that the commit hook makes": {hook: change, want: codePostDirty},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, tc.hook, "--check", tc.check)
			if tc.before != nil {
				tc.before(l)
			}

			out := l.land()
			assert.Equal(t, failedStatus, out.status, out.stderr)
			assert.Equal(t, tc.want, out.result())
			assert.Contains(t, out.lines, " M "+changedFile)
		})
	}
}

func TestLandingLandsTaskAfterCommandThatFails(t *testing.T) {
	t.Parallel()

	const landedBut = "The task landed, but "

	branch := "task/" + ref

	tests := map[string]struct {
		before func(l *landingFixture)

		// want returns the reports of the landing, each with a part of the
		// error of its command.
		want   func(l *landingFixture) []failedCommand
		repair func(l *landingFixture) string

		// after does what the caller does, and then runs the commands of the
		// reports in the clone.
		after func(l *landingFixture, commands [][]string)
		next  bool
		open  bool
	}{
		"aven does not close its task": {
			next: true, open: true,
			before: func(l *landingFixture) { l.fail("edit " + ref) },
			want: func(*landingFixture) []failedCommand {
				return []failedCommand{{
					command: "aven edit " + ref + " --status done", err: "Error: the database is locked",
					left: landedBut + "the aven task is still open. Run the aven command again.",
				}}
			},
			repair: func(*landingFixture) string { return stillOpen },
		},
		"git does not remove a locked worktree": {
			next:   true,
			before: func(l *landingFixture) { l.git(l.clone(), "worktree", "lock", l.wt) },
			want: func(l *landingFixture) []failedCommand {
				return []failedCommand{
					{
						command: "git worktree remove --force " + l.wt, err: "locked",
						left: landedBut + "its worktree still exists. " + again,
					},
					{
						command: "git branch -q -D " + branch, err: l.wt,
						left: landedBut + "its branch still exists. " + again,
					},
				}
			},
			repair: func(l *landingFixture) string { return l.worktreeRepair() + l.branchRepair(removeFirst) },
			after: func(l *landingFixture, commands [][]string) {
				assert.True(l.t, has(l.wt))
				assert.Contains(l.t, l.branches(l.clone()), branch)
				l.git(l.clone(), "worktree", "unlock", l.wt)

				for _, command := range commands {
					l.git(l.clone(), command[1:]...)
				}
			},
		},
		"another worktree keeps the branch": {
			before: func(l *landingFixture) {
				l.git(l.clone(), "worktree", "add", "-q", "--force", filepath.Join(l.tmp, "second"), branch)
			},
			want: func(l *landingFixture) []failedCommand {
				return []failedCommand{{
					command: "git branch -q -D " + branch, err: filepath.Join(l.tmp, "second"),
					left: landedBut + "its branch still exists. " + again,
				}}
			},
			repair: func(l *landingFixture) string { return l.branchRepair(repairFirst) },
			after: func(l *landingFixture, commands [][]string) {
				assert.False(l.t, has(l.wt))
				assert.Equal(l.t, []string{"main", branch}, l.branches(l.clone()))
				l.git(l.clone(), "worktree", "remove", filepath.Join(l.tmp, "second"))
				l.git(l.clone(), commands[0][1:]...)
			},
		},
		"git removes the worktree in part": {
			before: (*landingFixture).removeInPart,
			want: func(l *landingFixture) []failedCommand {
				return []failedCommand{
					{
						command: "git worktree remove --force " + l.wt,
						err:     "Permission denied",
						left: "The task landed, and git no longer lists its worktree, but the directory of the worktree still" +
							" exists. Repair the cause of the error, and delete the directory.",
					},
				}
			},
			repair: func(l *landingFixture) string {
				return "git deleted its record of the worktree " + l.wt + ", but the directory stays. Repair the cause that" +
					" the error of git names, and delete the directory with rm -rf " + l.wt + ". "
			},
			after: func(l *landingFixture, commands [][]string) {
				// A second run of the command fails, so only the caller can
				// delete the directory.
				assert.True(l.t, has(l.wt))
				assert.NotContains(l.t, l.git(l.clone(), "worktree", "list", "--porcelain"), "worktree "+l.wt)

				_, err := runGit(l.clone(), commands[0][1:]...)
				require.ErrorContains(l.t, err, "is not a working tree")
				require.NoError(l.t, os.Chmod(filepath.Join(l.wt, "ro"), 0o755))
				require.NoError(l.t, os.RemoveAll(l.wt))
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0")
			l.addOther(afterRef())
			tc.before(l)

			repair, flags := tc.repair(l), []string{}
			if tc.next {
				flags = append(flags, "--next")
			}

			// The failure status sends the caller to the reports.
			out := l.land(flags...)
			require.Equal(t, 1, out.status, out.stdout+out.stderr)
			assert.True(t, strings.HasPrefix(out.result(), "OK "), out.stdout)
			assert.Equal(t, subject, l.git(l.repo, "log", "-1", "--format=%s"))

			reports, want := out.failures(), tc.want(l)
			require.Len(t, reports, len(want), out.stdout)

			commands := [][]string{}

			for n, report := range reports {
				assert.Contains(t, report.err, want[n].err)

				report.err = want[n].err
				assert.Equal(t, want[n], report)

				commands = append(commands, strings.Fields(report.command))
			}

			assert.Regexp(t, `^TIMES commit=\S+$`, out.times())

			edits := []string{ref + " active"}
			if !tc.open {
				edits = append(edits, ref+" done")
			}

			other := statePending

			if tc.next {
				assert.True(t, strings.HasPrefix(out.action(), repair), out.action())
				assert.Equal(t, []string{otherRef}, l.refsOf(out.after()))

				edits = append(edits, otherRef+" active")
				other = stateInflight
			} else {
				assert.Equal(t, repair+thenNext, out.action())
				assert.Empty(t, out.after())
			}

			assert.Equal(t, map[string]string{ref: stateLanded, otherRef: other}, l.states())
			assert.Equal(t, edits, l.edits())
			assert.Contains(t, l.refused("land", ref), ref+" is landed")

			if tc.after != nil {
				tc.after(l, commands)
			}

			assert.False(t, has(l.wt))
			assert.NotContains(t, l.branches(l.clone()), branch)
		})
	}
}

func TestLandingUpdatesBaseBranchOfWorkClone(t *testing.T) {
	t.Parallel()

	// The fixer of a running task merges the base branch of the work clone,
	// and no other command might run before that merge.
	l := newLanding(t, "exit 0")
	l.assertLanded(l.land())
	assert.Equal(t, l.git(l.repo, "rev-parse", "main"), l.git(l.clone(), "rev-parse", "main"))
}

func TestNextUpdatesWorkCloneThatLandingDidNotUpdate(t *testing.T) {
	t.Parallel()

	// The lock file of the branch stops git only when the branch moves, so
	// the sync at the start of the landing passes.
	l := newLanding(t, "exit 0")
	lock := l.write("", l.clone(), "refs", "heads", "main.lock")

	// The report names the program without a command, which the check of
	// [fixture.finish] refuses.
	out := l.landMerged()
	l.assertLanded(out)

	reports := out.failures()
	require.Len(t, reports, 1)
	assert.True(t, strings.HasPrefix(reports[0].command, "git fetch -q"), reports[0].command)
	assert.Contains(t, reports[0].err, "main.lock")
	assert.Equal(t, "The task landed, but the main branch of the work clone lacks its commit. The next args or land"+
		" command of aven-ultra close updates that branch.", reports[0].left)

	require.NoError(t, os.Remove(lock))
	l.addOther(nil)
	assert.Equal(t, []string{otherRef}, l.next())
	assert.Equal(t, l.git(l.repo, "rev-parse", "main"), l.git(l.clone(), "rev-parse", "main"))
}

func TestLandingRecordsTimes(t *testing.T) {
	t.Parallel()

	// The first run of the hook drops the file of the task from the index,
	// so the landing commits a second time.
	l := newLanding(t, `test -e "$RAN" || { touch "$RAN"; git rm -q --cached `+changedFile+`; }; sleep 0.3`,
		"--check", "sleep 0.3")

	out := l.land()
	l.assertLanded(out)
	assert.Equal(t, changedFile, l.git(l.repo, "ls-tree", "--name-only", "HEAD"))
	assert.Regexp(t, `^TIMES check=\S+ commit=\S+$`, out.times())

	entry := l.lastLanding()
	assert.Equal(t, ref+" "+codeOK, entry.Ref+" "+entry.Result)
	assert.GreaterOrEqual(t, entry.Times[stepCheck], 0.3)

	// The time of the commit covers both attempts.
	assert.GreaterOrEqual(t, entry.Times[stepCommit], 0.6)
}

func TestLandingGivesMediansOfLandedTasks(t *testing.T) {
	t.Parallel()

	record := func(result string, times map[string]float64) landingRecord {
		return landingRecord{Ref: otherRef, Result: result, Times: times}
	}
	earlier := []landingRecord{
		record(codeOK, map[string]float64{stepCheck: 80, stepCommit: 10}),
		record(codeCheckFail, map[string]float64{stepCheck: 9000}),
		record(codeOK, map[string]float64{stepCheck: 90, stepCommit: 20}),
		record(codeCommitFail, map[string]float64{stepCheck: 9000, stepCommit: 9000}),
		record(codeOK, map[string]float64{stepCommit: 710}),
	}

	const both = `^TIMES check=\S+ \(median 1m25s\) commit=\S+ \(median 20s\)$`

	tests := map[string]struct {
		check  string
		hook   string
		result string
		want   string
	}{
		"a landed task": {check: recordRun, hook: "exit 0", result: codeOK, want: both},
		"a landed task of a run without a check": {
			hook: "exit 0", result: codeOK, want: `^TIMES commit=\S+ \(median 20s\)$`,
		},
		"a failed commit hook": {check: recordRun, hook: "exit 1", result: codeCommitFail, want: both},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, tc.hook, "--check", tc.check)
			l.edit(func(st *state) { st.Landings = earlier })

			assert.Regexp(t, tc.want, l.land().times())

			// The run keeps the earlier landings and adds this one.
			found := l.state().Landings
			assert.Equal(t, earlier, found[:len(found)-1])
			assert.Equal(t, ref+" "+tc.result, l.lastLanding().Ref+" "+l.lastLanding().Result)
		})
	}
}

func TestLandingThatRunCannotRecordPrintsItsResult(t *testing.T) {
	t.Parallel()

	// The check puts a directory in the place of the file that the next
	// write of the state takes. The name of that file holds the process ID of
	// the land command, which is the parent of the check.
	l := newLanding(t, "exit 0", "--check", `mkdir "$STATE.$PPID.tmp"; touch "$STATE.$PPID.tmp/x"; exit 1`)
	l.env["STATE"] = filepath.Join(l.run, stateFile)
	want := l.state()

	out := l.land()
	l.assertFailed(out, codeCheckFail)
	assert.True(t, strings.HasPrefix(out.stdout, "the run did not record this landing: "), out.stdout)
	assert.Regexp(t, `^TIMES check=\S+$`, out.times())

	want.Tasks[ref].State = stateApproved
	assert.Equal(t, want, l.state())
}

func TestLandingKeepsChangeThatCommitHookStages(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		hook string

		// files holds the files of the commit, and text is the content of the
		// file of the task.
		files string
		text  string
		runs  int
	}{
		"a file beyond the squash": {
			hook: "echo gen >gen.txt; git add gen.txt", files: changedFile + "\ngen.txt", text: "a\n", runs: 1,
		},

		// The second commit records the tree of the first one.
		"the same change to the file of the task": {
			hook: "echo b >a.txt; git add a.txt", files: changedFile, text: "b\n", runs: 2,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, `echo ran >>"$RAN"; `+tc.hook)
			l.assertLanded(l.land())
			assert.Equal(t, tc.files, l.git(l.repo, "ls-tree", "--name-only", "HEAD"))
			assert.Equal(t, tc.text, l.read(l.repo, changedFile))
			assert.Empty(t, l.git(l.repo, "status", "--porcelain"))
			assert.Equal(t, strings.Repeat("ran\n", tc.runs), l.read(l.ran))
		})
	}
}

func TestTaskLandsAfterStoppedStep(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		check string
		hook  string
		step  string
		want  string
	}{
		"a check that hangs":       {check: passesLater, hook: "exit 0", step: stepCheck, want: codeCheckTimeout},
		"a commit hook that hangs": {hook: passesLater, step: stepCommit, want: codeCommitTimeout},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// The service is down from the time when the step hangs. The
			// landing does not run the health command after a stopped step.
			l := newLanding(t, tc.hook, "--check", tc.check, "--health", `test ! -e "$PROCESS"`)
			l.env[graceEnv] = "1m"

			out, limit := l.landHung()
			l.assertEnded(l.hung())
			l.assertFailed(out, tc.want)

			// The end of the log shows where the step stopped.
			const waits = "the step waits for the engine"

			log := l.stepLog(tc.step)
			assert.Contains(t, out.lines, "the "+tc.step+" ran longer than the step timeout of "+strconv.Itoa(limit)+
				"s, so the landing stopped it, see "+log)
			assert.Contains(t, out.lines, waits)
			assert.Contains(t, l.read(log), waits)
			assert.Regexp(t, `^TIMES (check=\S+ )?`+tc.step+`=\S+$`, out.times())

			// The landing saw the step end on SIGINT, so it did not wait for
			// the grace time.
			entry := l.lastLanding()
			assert.Equal(t, ref+" "+tc.want, entry.Ref+" "+entry.Result)
			assert.GreaterOrEqual(t, entry.Times[tc.step], float64(limit))
			assert.Less(t, entry.Times[tc.step], 60.0)

			require.NoError(t, os.Remove(l.process))
			l.write("", l.ran)
			l.cmd("config", "--step-timeout", strconv.Itoa(defaultStepTimeout))
			l.assertLanded(l.land())
		})
	}
}

func TestStoppedCommitReportsCheckoutThatLandingCannotRestore(t *testing.T) {
	t.Parallel()

	// A git process that the landing kills can leave the lock file of the
	// index. The landing deletes its ref first when it restores the main
	// checkout, so the lock file exists before the reset.
	l := newLanding(t, passesLater, "--step-timeout", "1")
	lock := filepath.Join(l.repo, ".git", "index.lock")
	reset := []string{"git", "reset", "-q", "--hard", l.git(l.repo, "rev-parse", "HEAD")}

	l.wrapGit(`if test -n "$LOCK" && test "$1 $2" = "update-ref -d"; then touch "$LOCK"; fi`)

	l.env["LOCK"], l.env[lockWaitEnv] = lock, "1ms"

	out := l.land()
	require.Equal(t, failedStatus, out.status, out.stdout+out.stderr)
	assert.Equal(t, codeCommitTimeout, out.result())
	assert.Equal(t, len(out.lines)-1, out.at())
	assert.Regexp(t, `^TIMES commit=\S+$`, out.times())
	assert.True(
		t,
		strings.HasPrefix(out.action(), "The landing did not restore the main checkout. Repair it before the"+
			" next landing. Confirm that no git process runs in "+l.repo+", and remove the lock file that the error names."),
		out.action(),
	)

	// The output names the git command that failed and the lock file.
	assert.Contains(t, out.lines, notRestored)
	assert.Contains(t, out.lines, proc.Join(reset...)+" failed in "+l.repo+":")
	assert.Contains(t, out.stdout, lock)
	assert.NotEmpty(t, l.git(l.repo, "status", "--porcelain"))

	delete(l.env, "LOCK")
	require.NoError(t, os.Remove(lock))
	l.git(l.repo, reset[1:]...)
	l.git(l.repo, "clean", "-qfd")
	l.write("", l.ran)
	l.cmd("config", "--step-timeout", strconv.Itoa(defaultStepTimeout))
	l.assertLanded(l.land())
}

func TestSignalDuringRestoreLetsGitFinish(t *testing.T) {
	t.Parallel()

	signals := map[string]syscall.Signal{"TERM": syscall.SIGTERM, "HUP": syscall.SIGHUP}
	hooks := map[string]string{"a commit that fails": "exit 1", "a commit that the landing stops": hangs}

	for name, sig := range signals {
		for when, hook := range hooks {
			t.Run(name+" after "+when, func(t *testing.T) {
				t.Parallel()

				limit := defaultStepTimeout
				if hook == hangs {
					limit = 1
				}

				// The first git command of the restore ends the land command,
				// and it then does its work.
				l := newLanding(t, hook, "--step-timeout", strconv.Itoa(limit))
				l.env["RESET"] = filepath.Join(l.tmp, "reset")
				l.wrapGit(`if test "$1 $2 $3" = "reset -q --hard"; then
  kill -` + name + ` $PPID
  while kill -0 $PPID 2>/dev/null; do sleep 0.05; done
  "$REAL_GIT" "$@" && touch "$RESET"
  exit
fi`)

				out := l.start("land", ref).wait()
				assert.Equal(t, 128+int(sig), out.status, out.stdout+out.stderr)
				assert.NotContains(t, out.stdout, "RESULT")

				l.waitFor("the git reset did not pass", func() bool { return has(l.env["RESET"]) })
				assert.Empty(t, l.git(l.repo, "status", "--porcelain"))
			})
		}
	}
}

func TestSignalStopsStepThatRuns(t *testing.T) {
	t.Parallel()

	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0", "--check", hangs)
			landing := l.start("land", ref)
			process := l.hung()

			landing.signal(sig)

			out := landing.wait()
			assert.Equal(t, 128+int(sig), out.status, out.stderr)
			assert.NotContains(t, out.stdout, "RESULT")
			l.assertEnded(process)
		})
	}
}

func TestSignalDuringStopEndsCommandAfterStepStops(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// interrupted says that SIGINT starts the stop, and not the step
		// timeout.
		interrupted bool
		signal      syscall.Signal
	}{
		"a second SIGINT":                {interrupted: true, signal: syscall.SIGINT},
		"SIGTERM after the step timeout": {signal: syscall.SIGTERM},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0", "--check", outlastsInterrupt)
			l.env[graceEnv] = "1m"

			var landing *started

			if tc.interrupted {
				landing = l.start("land", ref)
				l.hung()
				landing.signal(syscall.SIGINT)
			} else {
				landing = l.startStop()
			}

			l.waitFor("the stop did not start", func() bool { return has(l.env["INTERRUPTED"]) })
			landing.signal(tc.signal)
			l.write("", l.ran)

			// The command ends by itself after the step. A signal that ends the
			// command during the stop gives the exit code -1.
			out := landing.wait()
			assert.Equal(t, 128+int(tc.signal), landing.ProcessState.ExitCode(), out.stderr)
			assert.NotContains(t, out.stdout, "RESULT")
			l.assertEnded(l.hung())
		})
	}
}

// startStop starts a landing whose step timeout ends while the step
// outlastsInterrupt runs, and it returns the landing during the stop. On a
// loaded host, SIGINT can end the step before the step starts to ignore it.
// So the function tries longer step timeouts.
func (l *landingFixture) startStop() *started {
	l.t.Helper()

	for n, limit := range []string{"1", "4", "20"} {
		l.cmd("config", "--step-timeout", limit)

		landing := l.start("land", ref)

		l.waitFor("the step timeout did not end", func() bool {
			return has(l.env["INTERRUPTED"]) || len(l.state().Landings) > n
		})

		if has(l.env["INTERRUPTED"]) {
			return landing
		}

		landing.wait()
	}

	require.Fail(l.t, "the step did not outlast SIGINT")

	return nil
}

func TestLandingKeepsSignalThatCallerIgnores(t *testing.T) {
	t.Parallel()

	// The land command inherits each signal that its caller ignores, such as
	// SIGHUP under nohup. The Go runtime does not keep an ignored SIGTERM.
	signals := map[string]syscall.Signal{"HUP": syscall.SIGHUP, "INT": syscall.SIGINT}
	for name, sig := range signals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0", "--check", holdStep)

			landing := &started{Cmd: l.command("land", ref), t: t}
			landing.Path = "/bin/sh"
			landing.Args = append([]string{"sh", "-c", `trap "" ` + name + `; exec "$0" "$@"`}, landing.Args...)
			landing.Stdout, landing.Stderr = &landing.stdout, &landing.stderr
			require.NoError(t, landing.Start())

			l.waitFor("the check did not start", func() bool { return has(l.ran) })
			landing.signal(sig)
			require.NoError(t, os.Remove(l.ran))
			l.assertLanded(l.newLanded(landing.wait()))
		})
	}
}
