package closer

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
)

// These texts are parts of the ACTION lines.
const (
	syncCommand   = "aven-ultra close args " + ref + " --sync '<reason and failing output>'"
	noteCommand   = "aven-ultra close set " + ref + " noted --note '<reason>'"
	closeCommand  = "aven-ultra close set " + ref + " closed --note '<evidence>'"
	landedCommand = "aven-ultra close set " + ref + " landed"

	// runNext is the action of a landing that passed without --next, and
	// startList is the start of the action with --next.
	runNext   = "Run aven-ultra close next, which starts each task that this landing lets start."
	startList = "Start one agent per object of the list that follows the RESULT line"

	// otherCommit closes a task whose change another commit made.
	otherCommit = " When another commit made the change, such as the commit of a task that covers this task, close the" +
		" task: " + closeCommand + "."
)

// movedBase is the action of the first CONFLICT.
func (l *landingFixture) movedBase() string {
	in := "cd " + proc.Quote(l.wt) + " && "
	merge := in + proc.Join("git", "merge", "--no-verify", "-m", "Merge branch 'main'", "main")
	file := l.skillFile("references/landing.md")

	return "The base branch main moved under the task, and the landing undid the merge. Repeat it with " + merge +
		", and read each conflict. When you can keep both sides of each conflict without a design choice, or when git" +
		" reports no conflict, finish the merge yourself as " + file + " says for CONFLICT, and land again. Otherwise undo" +
		" the merge with " + in + "git merge --abort, and sync the task: relaunch it with " + syncCommand +
		", and land it again after its launch ends approved or landable."
}

// changedCheckout is the action for a main checkout that an agent or a hook
// changed.
func changedCheckout(checkout string) string {
	return "An agent or a hook changed the main checkout " + checkout + ". Stop landing, find the cause, and repair the" +
		" checkout before the next landing."
}

// keptWorktree is the repair of a worktree that git did not remove.
func keptWorktree(worktree, clone string) string {
	path := proc.Quote(worktree)

	return "git did not remove the worktree " + worktree + ". Repair the cause that the error of git names, and run git" +
		" worktree remove --force " + path + " again in the clone " + clone + ". When git then answers that " + worktree +
		" is not a working tree, delete the directory with rm -rf " + path + ". "
}

// lostWorktree is the start of the action for a missing worktree.
func lostWorktree(clone string) string {
	return "The worktree of the task went missing after its review, and the run records no commit of the task on main." +
		" Run git worktree prune in the clone " + clone + "."
}

// addWorktreeAgain is the action for a missing worktree whose branch
// remains.
func addWorktreeAgain(worktree, clone string) string {
	return lostWorktree(clone) + " Then run " + proc.Join("git", "worktree", "add", worktree, taskHead) + " there," +
		" record the repair in notes.md, and land the task again."
}

// landingFacts returns the facts of the first failed landing of the task in
// the repository of the run.
func landingFacts(code string) *facts {
	return &facts{
		reference: func(name string) string { return name },
		code:      code, ref: ref, base: "main", branch: taskHead, worktree: "WT", repo: "REPO", clone: "CLONE",
		message: "MSG", step: stepCheck, log: "LOG", n: 1,
	}
}

// runActionCommand runs a shell command of an action as the caller does, and it returns
// its output.
func runActionCommand(t *testing.T, dir, command string) string {
	t.Helper()

	// The path of the shell keeps the test from a read of PATH.
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", command)
	cmd.Dir = dir

	cmd.Env = append(gitEnv(), "PATH="+systemPath)

	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s: %s", command, out)

	return string(out)
}

// commandIn returns the only group of a pattern in an action.
func commandIn(t *testing.T, action, pattern string) string {
	t.Helper()

	found := regexp.MustCompile(pattern).FindAllStringSubmatch(action, -1)
	require.Len(t, found, 1, action)

	return found[0][1]
}

// The action of BRANCHTAKEN is also what a result without an action of its
// own gives.
func TestEachFailedLandingHasAction(t *testing.T) {
	t.Parallel()

	fallback := landingFacts(codeBranchTaken).action()
	assert.Contains(t, fallback, "Another command created a branch with the name of the pull request branch")

	named := []string{}

	for _, code := range []string{
		codeCheckFail, codeCheckTimeout, codeCommitFail, codeCommitTimeout, codeConflict, codeDirty, codeEmpty,
		codeHealthFail, codeLocked, codeLogHasRef, codeLowMemory, codeMsgHasRef, codeNoMessage, codeNoWorktree, codeNotBase,
		codePostDirty, codeRefInDiff, codeTreeMismatch, codeWorktreeDirty,
	} {
		action := landingFacts(code).action()
		assert.NotEqual(t, fallback, action, code)

		if strings.Contains(action, "landing.md") {
			named = append(named, code)
		}
	}

	// The facts of a landing do not show what to do after these results. The
	// tests of package skill check that landing.md covers each of them.
	assert.Equal(t, []string{
		codeCheckFail, codeCheckTimeout, codeCommitFail, codeCommitTimeout, codeConflict, codeLowMemory,
	}, named)
}

func TestActionOfLandingThatPassed(t *testing.T) {
	t.Parallel()

	t.Run("a commit with the next command", func(t *testing.T) {
		t.Parallel()

		action := newLanding(t, "exit 0").land("--next").action()
		assert.True(t, strings.HasPrefix(action, startList), action)
		assert.Contains(t, action, "run aven-ultra close next")
	})

	t.Run("a pull request", func(t *testing.T) {
		t.Parallel()

		l := newLanding(t, "exit 0", "--target", "pr")
		assert.Equal(t, runNext+" Then push the branch "+prHead+" and open its pull request, as "+
			l.reference("pull-requests.md")+" says.", l.land().action())

		// The relaunch lands with the pull request that the task records.
		l.cmd("opened", ref, pullURL)
		l.cmd("args", ref, "--sync", "a conflict")

		action := l.land("--next").action()
		assert.True(t, strings.HasPrefix(action, startList), action)
		assert.Contains(t, action, "The task records the pull request "+pullURL+". Read its state before you push")
		assert.NotContains(t, action, "open its pull request")
	})
}

func TestActionRepairsFailedCommandsInOrderOfReports(t *testing.T) {
	t.Parallel()

	const (
		branch = "git did not delete the branch " + taskHead + ". %s, and then run git branch -q -D " + taskHead +
			" in the clone CLONE. "
		open = "The aven task is still open, because its aven command failed. Run aven edit " + ref + " --status done. "
	)

	tests := map[string]struct {
		unremoved string
		want      string
	}{
		"git keeps the worktree": {
			unremoved: leftWorktree,
			want: keptWorktree("WT", "CLONE") +
				fmt.Sprintf(branch, "Remove the worktree first, because it keeps the branch"),
		},
		// git deleted its record, so no worktree keeps the branch.
		"only the directory stays": {
			unremoved: leftDirectory,
			want: "git deleted its record of the worktree WT, but the directory stays. Repair the cause that the error of" +
				" git names, and delete the directory with rm -rf WT. " +
				fmt.Sprintf(
					branch,
					"Repair the cause that the error of git names",
				),
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := landingFacts(codeOK)
			f.unremoved, f.undeleted, f.open = tc.unremoved, true, true
			assert.Equal(t, tc.want+open+runNext, f.action())
		})
	}
}

func TestActionsQuotePathsAndBranchesOfCommands(t *testing.T) {
	t.Parallel()

	// The caller runs each command in a shell, and each command passes each
	// of these texts as one argument.
	const (
		wt, repo           = "/a b'$(c)/t-REF", "/a b'$(c)"
		theirWT, theirRepo = "/x y'$(z)/t-REF", "/x y'$(z)"
		branch, base, onto = "task/a'$(b)", "dev'$(d)", "trunk'$(t)"
	)

	tests := map[string]struct {
		change func(f *facts)
		code   string
		want   [][]string
	}{
		"a worktree that git keeps": {
			code:   codeOK,
			change: func(f *facts) { f.unremoved, f.undeleted = leftWorktree, true },
			want: [][]string{
				{"git", "worktree", "remove", "--force", wt}, {"rm", "-rf", wt}, {"git", "branch", "-q", "-D", branch},
			},
		},
		"a directory of a worktree that stays": {
			code:   codeOK,
			change: func(f *facts) { f.unremoved = leftDirectory },
			want:   [][]string{{"rm", "-rf", wt}},
		},
		"a worktree of another repository that git keeps": {
			code: codePR,
			change: func(f *facts) {
				f.others = []otherPull{{name: otherName, clone: theirRepo, worktree: theirWT, unremoved: leftWorktree}}
			},
			want: [][]string{{"git", "worktree", "remove", "--force", theirWT}, {"rm", "-rf", theirWT}},
		},
		"a missing worktree": {
			code:   codeNoWorktree,
			change: func(f *facts) { f.hasBranch = true },
			want:   [][]string{{"git", "worktree", "add", wt, branch}},
		},
		"a change that the base branch holds": {
			code:   codeEmpty,
			change: func(f *facts) { f.own = true },
			want:   [][]string{{"git", "log", "--oneline", base}},
		},
		"changes that the base branches of several repositories hold": {
			code: codeEmpty,
			change: func(f *facts) {
				f.own, f.all, f.owners = true, true, []checkoutBase{{repo, base}, {theirRepo, onto}}
			},
			want: [][]string{
				{"git", "-C", repo, "log", "--oneline", base}, {"git", "-C", theirRepo, "log", "--oneline", onto},
			},
		},
		"a branch without a change of its own": {
			code:   codeEmpty,
			change: func(*facts) {},
			want:   [][]string{{"git", "-C", wt, "reset", "-q", "--hard", base}},
		},
		"branches without a change of their own": {
			code:   codeEmpty,
			change: func(f *facts) { f.all, f.resets = true, []checkoutBase{{wt, base}, {theirWT, onto}} },
			want: [][]string{
				{"git", "-C", wt, "reset", "-q", "--hard", base}, {"git", "-C", theirWT, "reset", "-q", "--hard", onto},
			},
		},
		"an unfinished merge": {
			code:   codeWorktreeDirty,
			change: func(f *facts) { f.merging = true },
			want:   [][]string{{"cd", wt}, {"git", "merge", "--abort"}},
		},
		"a stopped squash": {
			code:   codeDirty,
			change: func(f *facts) { f.squash = squashRef(branch) },
			want: [][]string{
				{"git", "-C", repo, "reset", "-q", "--hard"},
				{"git", "-C", repo, "update-ref", "-d", squashRef(branch)},
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := landingFacts(tc.code)
			f.worktree, f.repo, f.branch, f.base = wt, repo, branch, base
			tc.change(f)

			for _, command := range tc.want {
				assert.Contains(t, f.action(), proc.Join(command...))
			}
		})
	}
}

func TestActionOfMissingWorktreeAndBranchQuotesReason(t *testing.T) {
	t.Parallel()

	f := landingFacts(codeNoWorktree)
	f.worktree, f.branch, f.resumes = "/a b'$(c)/t-REF", "task/a'$(b)", true

	command := commandIn(t, f.action(), `Sync the task with aven-ultra close (.*) The relaunch cuts`)
	words := strings.Split(runActionCommand(t, t.TempDir(), `set -- `+command+`; printf '%s\n' "$@"`), "\n")
	require.Len(t, words, 5)
	assert.Equal(t, []string{"args", ref, "--sync"}, words[:3])
	assert.True(t, strings.HasPrefix(words[3], "The landing found neither the worktree "+f.worktree+" nor the branch "+
		f.branch+" of the task."), words[3])
}

func TestActionDeletesOnlyDirectoryOfWorktree(t *testing.T) {
	t.Parallel()

	// A shell splits an unquoted path at its space, so the command then
	// deletes the other two directories.
	tmp := t.TempDir()
	wt := filepath.Join(tmp, "a b", "t-"+ref)
	first, second := filepath.Join(tmp, "a"), filepath.Join(tmp, "b", "t-"+ref)

	for _, dir := range []string{wt, first, second} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}

	f := landingFacts(codeOK)
	f.unremoved, f.worktree = leftDirectory, wt

	runActionCommand(t, tmp, commandIn(t, f.action(), `with (rm -rf .*)\. Run aven-ultra close`))
	assert.False(t, has(wt))
	assert.True(t, has(first))
	assert.True(t, has(second))
}

func TestActionOfRefInCommitMessageMakesOneCommit(t *testing.T) {
	t.Parallel()

	const (
		base    = "dev'$(d)"
		message = "feat: add a file\n\nAdd a file to the repository."
	)

	f := makeFixture(t)
	dir := filepath.Join(f.tmp, "a b'$(c)")
	wt := filepath.Join(dir, "wt")

	copyTemplate(t, wt)
	f.git(wt, "branch", base)
	f.git(wt, "switch", "-q", "-c", taskHead)
	f.commitFile(wt, changedFile, "a\n", "wip\n\nFor "+ref+".")
	f.git(wt, "commit", "-q", "--allow-empty", "-m", "wip")

	facts := landingFacts(codeLogHasRef)
	facts.worktree, facts.base = wt, base
	facts.message = f.write(message+"\n", dir, "run dir", "msg.txt")

	runActionCommand(t, f.tmp, commandIn(t, facts.action(), `: (cd .*)\. Then land again\.`))
	assert.Equal(t, message, f.git(wt, "log", "--format=%B", base+"..HEAD"))
	assert.Equal(t, changedFile, f.git(wt, "ls-tree", "--name-only", "HEAD"))
}

func TestActionOfFaultBeforeCheck(t *testing.T) {
	t.Parallel()

	message := func(l *landingFixture) string { return filepath.Join(l.taskDir(ref), "msg.txt") }

	tests := map[string]struct {
		fault  func(l *landingFixture)
		action func(l *landingFixture) string
		want   string
	}{
		"a file that an agent left": {
			fault: func(l *landingFixture) { l.write("probe\n", l.wt, "probe.txt") },
			want:  codeWorktreeDirty,
			action: func(l *landingFixture) string {
				return "The worktree " + l.wt + " holds changes that the task branch lacks. Delete probe files and built" +
					" binaries there, commit real changes with git add -A and git commit --no-verify, and land again."
			},
		},
		"no commit message": {
			fault: func(l *landingFixture) { l.write("\n", message(l)) },
			want:  codeNoMessage,
			action: func(l *landingFixture) string {
				return message(
					l,
				) + " does not exist or holds no text. Relaunch the task with aven-ultra close args " + ref +
					" --sync '<a reason that asks for the commit message of the whole change>'. The sync agent then writes" +
					" the message, and a reviewer checks it. Land the task again after its launch ends approved or landable."
			},
		},
		"a task ref in the commit message": {
			fault: func(l *landingFixture) { l.write("feat: add a file for "+ref+"\n", message(l)) },
			want:  codeMsgHasRef,
			action: func(l *landingFixture) string {
				return "Remove each task ref from " + message(l) + ", and land again."
			},
		},
		"a task ref in the change": {
			fault: func(l *landingFixture) { l.commitFile(l.wt, "b.txt", "see "+ref+"\n", "wip") },
			want:  codeRefInDiff,
			action: func(l *landingFixture) string {
				return "Remove each task ref from the lines that the change adds in " + l.wt + ", commit with git add -A and" +
					" git commit --no-verify, and land again."
			},
		},
		"a base branch that moved": {
			fault:  func(l *landingFixture) { l.commitFile(l.repo, changedFile, "other\n", "other") },
			want:   codeConflict,
			action: (*landingFixture).movedBase,
		},
		"a changed main checkout": {
			fault:  func(l *landingFixture) { l.write("left\n", l.repo, "left.txt") },
			want:   codeDirty,
			action: func(l *landingFixture) string { return changedCheckout(l.repo) },
		},
		"a main checkout on another branch": {
			fault:  func(l *landingFixture) { l.git(l.repo, "switch", "-q", "-c", "work") },
			want:   codeNotBase,
			action: func(l *landingFixture) string { return changedCheckout(l.repo) },
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0")
			tc.fault(l)
			assert.Equal(t, tc.action(l), l.failsWith(tc.want).action())
			assert.Equal(t, map[string]int{tc.want: 1}, l.task(ref).Failures)
		})
	}
}

// landAfterStop stops the landing of the task during its commit hook with
// SIGTERM, as the exit of the shell that started it does. Then it changes
// the main checkout, and it lands a task, which must fail with DIRTY. writes
// is what the hook runs before it hangs. A later run of the hook passes.
func landAfterStop(
	t *testing.T,
	writes string,
	change func(l *landingFixture),
	lands string,
) (*landingFixture, *landed) {
	t.Helper()

	l := newLanding(t, `test -e "$RAN" || { touch "$RAN"; `+writes+hangs+`; }`)
	landing := l.start("land", ref)
	process := l.hung()

	landing.signal(syscall.SIGTERM)
	landing.wait()
	l.assertEnded(process)
	change(l)

	out := l.newLanded(l.exec("land", lands))
	require.Equal(t, failedStatus, out.status, out.stdout+out.stderr)
	require.Equal(t, "RESULT "+lands+" "+codeDirty, out.lines[len(out.lines)-1])
	assert.Equal(t, map[string]int{codeDirty: 1}, l.task(lands).Failures)

	return l, out
}

func TestActionOfSquashThatStoppedLandingLeft(t *testing.T) {
	t.Parallel()

	const alone = "The main checkout holds no other change."

	nothing := func(*landingFixture) {}

	tests := map[string]struct {
		change func(l *landingFixture)

		// repair repairs the main checkout before the command of the action
		// runs.
		repair func(l *landingFixture)
		writes string
		lands  string
		status string
		want   string
		ending string
	}{
		"the squash alone": {
			change: nothing, repair: nothing, lands: ref, status: "A  " + changedFile, want: alone,
		},
		"the squash and a file of the hook": {
			writes: "echo gen >gen.txt; ",
			change: nothing,
			repair: func(l *landingFixture) { require.NoError(l.t, os.Remove(filepath.Join(l.repo, "gen.txt"))) },
			lands:  ref,
			status: "A  " + changedFile + "\n?? gen.txt",
			want:   "The main checkout also holds changes that the squash did not stage",
		},
		// Nothing else reports that the landing of the first task did not
		// finish.
		"the squash and a landing of another task": {
			change: func(l *landingFixture) {
				l.triage(map[string]any{"ref": ref, "files": []string{changedFile}}, row(otherRef))
				require.Equal(l.t, []string{otherRef}, l.next())
				l.commitFile(l.worktree(otherRef), "b.txt", "b\n", "wip")
				l.write("feat: add another file\n", l.taskDir(otherRef), "msg.txt")
			},
			repair: nothing,
			lands:  otherRef,
			status: "A  " + changedFile,
			want:   alone,
			ending: " The landing of the task of " + taskHead + " did not finish, so land that task again too.",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l, out := landAfterStop(t, tc.writes, tc.change, tc.lands)
			assert.Equal(t, tc.status, l.git(l.repo, "status", "--porcelain"))

			discard := proc.Join("git", "-C", l.repo, "reset", "-q", "--hard") + " && " +
				proc.Join("git", "-C", l.repo, "update-ref", "-d", "refs/ultraclose/"+taskHead)
			action := l.action(out.stdout)
			assert.True(
				t,
				strings.HasPrefix(action, "An earlier landing stopped during its squash of "+taskHead+","),
				action,
			)
			assert.Contains(t, action, "the change of "+taskHead+" staged in the main checkout "+l.repo+". "+tc.want)
			assert.True(t, strings.HasSuffix(
				action, " with "+discard+", and land again in a background Bash call."+tc.ending,
			), action)

			tc.repair(l)
			runActionCommand(t, l.tmp, discard)
			assert.Empty(t, l.git(l.repo, "status", "--porcelain"))
			assert.Empty(t, l.git(l.repo, "for-each-ref", squashRefs))
			l.assertLanded(l.land())
		})
	}
}

func TestActionDoesNotBlameStoppedLandingForOtherChange(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		change func(l *landingFixture)
	}{
		"a file that an agent staged": {change: func(l *landingFixture) {
			l.write("other\n", l.repo, "other.txt")
			l.git(l.repo, "add", "other.txt")
		}},
		// The landing stopped after its commit and before it deleted the ref
		// of its squash.
		"a committed squash": {change: func(l *landingFixture) {
			l.git(l.repo, "commit", "-q", "--no-verify", "-m", "squash")
			l.write("junk\n", l.repo, "junk.txt")
		}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l, out := landAfterStop(t, "", tc.change, ref)
			assert.Equal(t, changedCheckout(l.repo), out.action())
		})
	}
}

func TestLandingRefusesCommitThatDidNotRecordStagedTree(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// hook is the pre-commit hook, and after is the post-commit hook.
		hook  string
		after string

		// held is a file of the first commit of main.
		held string
	}{
		// Both commits record the same tree, but that tree lacks a staged
		// path.
		"a removed staged path": {
			hook: "git rm -q --cached " + changedFile + "; echo gen >gen.txt; git add gen.txt",
		},
		"a removed path beyond the squash": {hook: "git rm -q --cached b.txt", held: "b.txt"},
		"a change of the task file that differs on each run": {
			hook: `echo ran >>"$RAN"; cp "$RAN" ` + changedFile + `; git add ` + changedFile,
		},
		// The commit of the hook runs the hook again. The commit of the
		// landing then does not sit on HEAD.
		"a hook that commits": {
			hook: "exit 0",
			after: `test -e "$RAN" && exit 0
echo ran >"$RAN"
echo gen >gen.txt
git add gen.txt
git commit -q --no-verify -m gen`,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newGitFixture(t)

			if tc.held != "" {
				f.write("b\n", f.repo, tc.held)
				f.git(f.repo, "add", tc.held)
				f.git(f.repo, "commit", "-q", "--amend", "--no-edit")
			}

			l := f.ready(tc.hook)

			if tc.after != "" {
				file := f.write("#!/bin/sh\n"+tc.after+"\n", f.repo, ".git", "hooks", "post-commit")
				require.NoError(t, os.Chmod(file, 0o755))
			}

			out := l.land()
			l.assertFailed(out, codeTreeMismatch)
			assert.Equal(t, changedCheckout(l.repo), out.action())
			assert.Equal(t, tc.held, l.git(l.repo, "ls-tree", "--name-only", "HEAD"))
		})
	}
}

func TestActionNotesTaskAfterSecondSyncThatFailsForSameReason(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0")
	l.commitFile(l.repo, changedFile, "other\n", "other")

	// A sync follows the first failure and the second failure.
	assert.Equal(t, l.movedBase(), l.failsWith(codeConflict).action())
	assert.Equal(t, l.movedBase(), l.failsWith(codeConflict).action())
	assert.Equal(
		t,
		l.movedBase()+" The task has ended in CONFLICT 3 times. When the last two syncs of the task failed for"+
			" the same reason, note the task in place of another sync: "+noteCommand+".",
		l.failsWith(codeConflict).action(),
	)
	assert.Equal(t, map[string]int{codeConflict: 3}, l.task(ref).Failures)
}

// repeatMerge runs the merge command of a CONFLICT action, which stops at
// the conflict, and it returns the command that undoes the merge.
func (l *landingFixture) repeatMerge() string {
	l.t.Helper()

	action := l.failsWith(codeConflict).action()
	require.Empty(l.t, l.git(l.wt, "status", "--porcelain"))

	runActionCommand(l.t, l.repo, commandIn(l.t, action, "Repeat it with (.*), and read each conflict")+" || true")
	require.Equal(l.t, "AA "+changedFile, l.git(l.wt, "status", "--porcelain"))

	return commandIn(l.t, action, "undo the merge with (.*), and sync the task")
}

func TestLandingTakesConflictThatCallerResolved(t *testing.T) {
	t.Parallel()

	for _, target := range []string{"main", "pr"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0", "--target", target, "--check", recordRun)
			l.commitFile(l.repo, changedFile, "other\n", "other")
			l.repeatMerge()
			assert.False(t, has(l.ran))

			// The caller finishes the merge as landing.md says.
			l.write("other\na\n", l.wt, changedFile)
			runActionCommand(t, l.wt, "git add "+changedFile+" && git commit --no-verify --no-edit")

			out := l.land()
			assert.True(t, has(l.ran))

			dir, landed := l.repo, "main"

			if target == "pr" {
				assert.Equal(t, l.proposal(prHead), out.result())

				dir, landed = l.clone(), prHead
			} else {
				l.assertLanded(out)
			}

			assert.Equal(t, "other\na", l.git(dir, "show", landed+":"+changedFile))
		})
	}
}

func TestActionUndoesMergeBeforeSync(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0")
	l.commitFile(l.repo, changedFile, "other\n", "other")

	head := l.git(l.wt, "rev-parse", "HEAD")
	runActionCommand(t, l.repo, l.repeatMerge())
	assert.Equal(t, head, l.git(l.wt, "rev-parse", "HEAD"))
	assert.Empty(t, l.git(l.wt, "status", "--porcelain"))
	l.cmd("args", ref, "--sync", "a conflict")
}

func TestActionUndoesUnfinishedMerge(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0")
	l.commitFile(l.repo, changedFile, "other\n", "other")

	// The session stops before it resolves the conflict, and a new session
	// lands the task again.
	head := l.git(l.wt, "rev-parse", "HEAD")
	l.repeatMerge()

	action := l.failsWith(codeWorktreeDirty).action()
	assert.NotContains(t, action, "git add")

	runActionCommand(t, l.repo, commandIn(t, action, "Undo the merge with (.*), and land again"))
	assert.Equal(t, head, l.git(l.wt, "rev-parse", "HEAD"))
	l.failsWith(codeConflict)
}

func TestActionOfDownService(t *testing.T) {
	t.Parallel()

	const repair = " Repair the service and land again. Do not sync the task."

	t.Run("before the landing", func(t *testing.T) {
		t.Parallel()

		l := newLanding(t, "exit 0", "--health", healthCommand)

		for range 2 {
			assert.Equal(t, "The health command failed before the merge, so a service that the check or a commit hook"+
				" requires is down."+repair, l.failsWith(codeHealthFail).action())
		}

		// The run does not count a landing that the service kept from its start.
		assert.Empty(t, l.task(ref).Failures)
	})

	t.Run("after each check", func(t *testing.T) {
		t.Parallel()

		l := newLanding(t, "exit 0", "--check", stopEngine, "--health", healthCommand)

		l.write("", l.engine)
		assert.Equal(
			t,
			"The health command failed after the check failed, so a service stopped during the check."+repair,
			l.failsWith(codeHealthFail).action(),
		)
		l.write("", l.engine)
		assert.Equal(
			t,
			"The health command failed after a failed step of this task 2 times. Do not land the task again."+
				" Read "+l.stepLog(stepCheck)+". When the log shows that the change causes the failure, such as with a test"+
				" that stops the service, sync the task with that log as the reason: "+syncCommand+". Otherwise note the"+
				" task: "+noteCommand+".",
			l.failsWith(codeHealthFail).action(),
		)
		assert.Equal(t, map[string]int{codeHealthFail: 2}, l.task(ref).Failures)
	})
}

func TestLandingNamesFailureOfEnvironment(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		step  string
		code  string
		line  string
		cause string
	}{
		"a check that names a lack of memory": {
			step: stepCheck, code: codeCheckFail, line: "signal: killed", cause: "a lack of memory",
		},
		"a commit that names a full disk": {
			step: stepCommit, code: codeCommitFail, cause: "a full disk",
			line: "write /tmp/go-build/b001: No space left on device",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fails := "echo 'ok app/api'; echo '" + tc.line + "'; echo FAIL; exit 1"

			var l *landingFixture

			if tc.step == stepCheck {
				l = newLanding(t, "exit 0", "--check", fails)
			} else {
				l = newLanding(t, fails)
			}

			out, log := l.land(), l.stepLog(tc.step)
			l.assertFailed(out, tc.code)
			assert.Equal(t, "FAIL\nthe log of the "+tc.step+" names "+tc.cause+": "+tc.line,
				strings.Join(out.detail()[len(out.detail())-2:], "\n"))

			// The line can also be part of the output of a failed test.
			assert.Equal(
				t,
				"A line of "+log+" names "+tc.cause+", and the output quotes that line before this ACTION line."+
					" When that line shows why the "+tc.step+" failed, the environment stopped the "+tc.step+". In that case,"+
					" repair the environment and land again, and do not sync the task. When that line is only part of the output"+
					" of a failed test, such as a test that reports a killed process, find the cause in the failing output, and"+
					" act on it as "+l.reference("landing.md")+" says for "+tc.code+".",
				out.action(),
			)

			assert.Equal(
				t,
				"The log of the "+tc.step+" names "+tc.cause+", and this is failed landing 2 of the task with"+
					" that cause. Do not land the task again. Read "+log+". When the log shows that the change causes the"+
					" failure, such as with a test that fills the memory or the disk, or with a failed test whose output only"+
					" quotes such a line, sync the task with that log as the reason: "+syncCommand+". Otherwise note the task: "+
					noteCommand+".",
				l.failsWith(tc.code).action(),
			)
			assert.Equal(t, map[string]int{tc.cause: 2}, l.task(ref).Failures)
		})
	}
}

func TestActionOfFailedStep(t *testing.T) {
	t.Parallel()

	// The log holds words that look like a killed process.
	const line = "FAIL: TestKilledWorker (exit status 1)"

	l := newLanding(t, "exit 0", "--check", "echo '"+line+"'; exit 1")
	want := "The check failed, which does not show that the task must change. Find the cause in the failing output and in " +
		l.stepLog(
			stepCheck,
		) + ". Act on that cause as " + l.reference(
		"landing.md",
	) + " says for CHECKFAIL."

	out := l.failsWith(codeCheckFail)
	assert.Equal(t, want, out.action())
	assert.Equal(t, []string{line}, out.detail())
	assert.Equal(t, want+" The task has ended in CHECKFAIL 2 times.", l.failsWith(codeCheckFail).action())
	assert.Equal(t, map[string]int{codeCheckFail: 2}, l.task(ref).Failures)
}

func TestEnvironmentFailure(t *testing.T) {
	t.Parallel()

	const (
		memory = "a lack of memory"
		full   = "cp: No space left on device"
	)

	tests := map[string]struct {
		log   string
		cause string
		line  string
	}{
		"no line names a failure": {log: "ok\nFAIL app\nexit status 1\n"},
		"a line far from the end": {
			log: "signal: killed\n" + strings.Repeat("ok\n", 100), cause: memory, line: "signal: killed",
		},
		"the first line that names a failure": {log: full + "\nKilled\n", cause: "a full disk", line: full},
		"a process that the shell reports as killed": {
			log: "sh: line 1: 4242 Killed go test ./...", cause: memory, line: "sh: line 1: 4242 Killed go test ./...",
		},
		"the exit status of a killed process": {
			log: "FAIL app/store [exit status 137]\n", cause: memory, line: "FAIL app/store [exit status 137]",
		},
		"a failed test that reports a killed process": {
			log:   `  run_test.go:42: got error "signal: killed", want "deadline"`,
			cause: memory,
			line:  `run_test.go:42: got error "signal: killed", want "deadline"`,
		},
		"a failed allocation": {
			log: "fork: Cannot allocate memory\n", cause: memory, line: "fork: Cannot allocate memory",
		},
		"the status of make": {
			log: "make: *** [Makefile:4: test] Error 137\n", cause: memory,
			line: "make: *** [Makefile:4: test] Error 137",
		},
		"a word that holds the marker": {log: "TestKilledWorker\nError 1375\n"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cause, line := environmentFailure(tc.log)
			assert.Equal(t, tc.cause, cause)
			assert.Equal(t, tc.line, line)
		})
	}
}

func TestLandingReadsProgressUpdatesAsLines(t *testing.T) {
	t.Parallel()

	const progress = `n=0; while test $n -lt 100; do printf 'progress %s\r' $n; n=$((n+1)); done; ` +
		`printf 'signal: killed\r\n'; exit 1`

	l := newLanding(t, "exit 0", "--check", progress)

	want := make([]string, 0, 41)
	for n := 61; n < 100; n++ {
		want = append(want, fmt.Sprintf("progress %d", n))
	}

	want = append(want, "signal: killed", "the log of the check names a lack of memory: signal: killed")

	out := l.failsWith(codeCheckFail)
	assert.Equal(t, want, out.detail())
	assert.NotContains(t, out.stdout, "\r")
}

func TestActionOfStoppedStep(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--check", hangs)

	out, _ := l.landHung()
	l.assertEnded(l.hung())
	require.Equal(t, codeCheckTimeout, out.result())

	want := func(n int) string {
		text := "The landing stopped the check, which does not show that the task must change. Find the cause in the last" +
			" lines of " + l.stepLog(
			stepCheck,
		) + ". Act on that cause as " + l.reference(
			"landing.md",
		) + " says for" +
			" CHECKTIMEOUT, before you start another landing."
		if n == 1 {
			return text
		}

		return fmt.Sprintf(
			"%s The task has ended in CHECKTIMEOUT %d times. When the log ends at the same place as in the"+
				" earlier landing, do not land the task again. Sync the task with the log when the log shows that the change"+
				" causes the wait: %s. Otherwise note the task: %s.",
			text,
			n,
			syncCommand,
			noteCommand,
		)
	}

	// On a loaded host, landHung lands the task more than one time.
	n := l.task(ref).Failures[codeCheckTimeout]
	assert.Equal(t, want(n), out.action())
	assert.Equal(t, want(n+1), l.failsWith(codeCheckTimeout).action())
}

func TestActionOfMissingWorktree(t *testing.T) {
	t.Parallel()

	t.Run("the branch remains", func(t *testing.T) {
		t.Parallel()

		l := newLanding(t, "exit 0")
		clone := l.clone()
		l.git(clone, "worktree", "remove", "--force", l.wt)

		out := l.land()
		l.assertFailed(out, codeNoWorktree)
		assert.Equal(t, addWorktreeAgain(l.wt, clone), out.action())
		assert.Equal(t, stateApproved, l.task(ref).State)
		assert.Equal(t, map[string]int{codeNoWorktree: 1}, l.task(ref).Failures)

		l.git(clone, "worktree", "prune")
		l.git(clone, "worktree", "add", "-q", l.wt, taskHead)
		l.assertLanded(l.land())
	})

	t.Run("the branch is gone as well", func(t *testing.T) {
		t.Parallel()

		l := newLanding(t, "exit 0")
		clone := l.clone()
		l.git(clone, "worktree", "remove", "--force", l.wt)
		l.git(clone, "branch", "-q", "-D", taskHead)
		assert.Equal(t, lostWorktree(clone)+" The branch "+taskHead+" is gone as well, so relaunch the task with"+
			" aven-ultra close args "+ref+". The relaunch starts from main at the implementer. Land the task after its"+
			" launch ends approved or landable.", l.failsWith(codeNoWorktree).action())
		assert.Nil(t, l.one(l.cmd("args", ref)).Task.Resume)
	})
}

// landKilledAt lands the task, and SIGKILL ends the landing at the git
// command whose first arguments are the given words. So the landing stops
// between two of its steps, before that command runs.
func (l *landingFixture) landKilledAt(words string) {
	l.t.Helper()

	args := make([]string, 0, len(strings.Fields(words)))
	for n := range strings.Fields(words) {
		args = append(args, fmt.Sprintf("$%d", n+1))
	}

	// The directory bin comes first on the PATH of the commands.
	wrapper := l.write(`#!/bin/sh
if [ "`+strings.Join(args, " ")+`" = "`+words+`" ]; then
	kill -KILL $PPID
	exit 1
fi
exec `+proc.Quote(gitPath)+` "$@"
`, l.tmp, "bin", "git")
	require.NoError(l.t, os.Chmod(wrapper, 0o755))

	const killed = 128 + int(syscall.SIGKILL)

	require.Equal(l.t, killed, l.start("land", ref).wait().status)
	require.NoError(l.t, os.Remove(wrapper))
}

func TestLandingAfterLandingThatStoppedAfterItsCommit(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// stop holds the first words of the git command at which the first
		// landing stops.
		stop string
		code string

		// The format argument is the commit of the first landing.
		want     string
		worktree bool
	}{
		"before it removed the worktree": {
			stop:     "worktree remove --force",
			worktree: true,
			code:     codeEmpty,
			want: "An earlier landing of the task recorded the commit %s on main, and then it stopped before it removed the" +
				" worktree. The task has landed. Run " + landedCommand + ", which sets the aven task to done and removes the" +
				" worktree and the branch. Do not sync the task.",
		},
		"before it deleted the branch": {
			stop: "branch -q -D",
			code: codeNoWorktree,
			want: "An earlier landing recorded the commit %s of the task on main, removed the worktree, and then stopped. The" +
				" task has landed. Run " + landedCommand + ", which sets the aven task to done.",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0")
			l.landKilledAt(tc.stop)
			assert.Equal(t, subject, l.git(l.repo, "log", "-1", "--format=%s"))
			assert.Equal(t, stateApproved, l.task(ref).State)
			assert.Equal(t, tc.worktree, has(l.wt))

			commit := l.git(l.repo, "rev-parse", "--short", "HEAD")
			assert.Equal(t, fmt.Sprintf(tc.want, commit), l.failsWith(tc.code).action())

			assert.Equal(t, ref+" landed\n", l.set(ref, stateLanded))
			assert.False(t, has(l.wt))
			assert.Equal(t, []string{"main"}, l.branches(l.clone()))
			assert.Contains(t, l.edits(), ref+" done")
			assert.Equal(t, []string{endedText}, l.status("ended"))
		})
	}
}

func TestRelaunchDropsCommitOfEarlierLanding(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0")
	l.assertLanded(l.land())
	assert.NotEmpty(t, l.task(ref).Commit)

	l.cmd("args", ref)
	assert.Empty(t, l.task(ref).Commit)

	// The base branch lacks the commit of the new attempt.
	l.commitFile(l.wt, "b.txt", "b\n", "wip")
	l.git(l.clone(), "worktree", "remove", "--force", l.wt)
	assert.Equal(t, addWorktreeAgain(l.wt, l.clone()), l.failsWith(codeNoWorktree).action())
}

func TestActionOfChangeThatBaseBranchHolds(t *testing.T) {
	t.Parallel()

	const found = "A commit of main made the change of the task. Find that commit, such as with git log --oneline main --" +
		" <file> for a file of the task. When the commit comes from this task, the task has landed, so run " +
		landedCommand + "."

	t.Run("another commit", func(t *testing.T) {
		t.Parallel()

		l := newLanding(t, "exit 0")
		l.commitFile(l.repo, changedFile, "a\n", "other")
		assert.Equal(t, found+otherCommit+dontSync, l.failsWith(codeEmpty).action())
	})

	t.Run("the merge of the pull request during a relaunch", func(t *testing.T) {
		t.Parallel()

		l := newRelaunchedProposal(t)
		l.mergePull(l.repo, l.clone(), prHead)
		assert.Equal(
			t,
			found+" The merge of the pull request "+pullURL+" of the task is such a commit, so read the state of"+
				" that pull request with mcp__github__pull_request_read."+otherCommit+" Close the pull request "+pullURL+
				" first when it is open."+dontSync,
			l.failsWith(codeEmpty).action(),
		)

		l.set(ref, stateLanded)
		assert.Equal(t, []string{"main"}, l.branches(l.clone()))
		assert.False(t, has(l.wt))
		assert.Contains(t, l.edits(), ref+" done")
	})
}

// newRelaunchedProposal returns a run that proposed its task, recorded the
// pull request, and started the task again.
func newRelaunchedProposal(t *testing.T) *landingFixture {
	t.Helper()

	l := newLanding(t, "exit 0", "--target", "pr")
	require.Zero(t, l.land().status)
	l.cmd("opened", ref, pullURL)
	l.cmd("args", ref, "--sync", "a conflict")

	return l
}

func TestActionOfBranchWithoutChangeOfItsOwn(t *testing.T) {
	t.Parallel()

	unchanged := func(branch string) string {
		return branch + " holds no change of its own. Read the summary and the notes of the last result of the task. When" +
			" they say that the task does not need a change, close the task: " + closeCommand + "."
	}

	t.Run("a commit that a second commit cancels", func(t *testing.T) {
		t.Parallel()

		l := newLanding(t, "exit 0")
		l.commitRemoval(l.wt, changedFile)
		assert.Equal(t, unchanged(taskHead)+resetSteps(l.wt)+dontSync, l.failsWith(codeEmpty).action())

		// After the reset, the relaunch starts at the implementer.
		l.git(l.wt, "reset", "-q", "--hard", "main")
		assert.Nil(t, l.one(l.cmd("args", ref)).Task.Resume)
		assert.Equal(t, unchanged(taskHead)+" Otherwise note the task, which has ended in EMPTY 2 times: "+noteCommand+
			"."+dontSync, l.failsWith(codeEmpty).action())
	})

	// The push of the reset branch replaces the branch of the pull request.
	t.Run("a relaunch that reverts the change of the pull request", func(t *testing.T) {
		t.Parallel()

		l := newRelaunchedProposal(t)
		l.commitRemoval(l.wt, changedFile)
		assert.Equal(t, unchanged(prHead)+" Close the pull request "+pullURL+" first when it is open."+resetSteps(l.wt)+
			" The remote holds the branch of that pull request, so set force_with_lease on the next push."+dontSync,
			l.failsWith(codeEmpty).action())
	})
}

func TestSlowSteps(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		times   map[string]float64
		typical map[string]float64
		want    []string
	}{
		"more than twice the median and a minute longer": {
			times:   map[string]float64{stepCheck: 200, stepCommit: 81},
			typical: map[string]float64{stepCheck: 90, stepCommit: 20},
			want:    []string{stepCheck, stepCommit},
		},
		"twice the median": {
			times: map[string]float64{stepCheck: 180}, typical: map[string]float64{stepCheck: 90}, want: []string{},
		},
		"a minute longer than the median": {
			times: map[string]float64{stepCommit: 80}, typical: map[string]float64{stepCommit: 20}, want: []string{},
		},
		"less than a minute longer than the median": {
			times: map[string]float64{stepCommit: 70}, typical: map[string]float64{stepCommit: 20}, want: []string{},
		},
		"a step without a median": {
			times: map[string]float64{stepCheck: 9000}, typical: map[string]float64{stepCommit: 20}, want: []string{},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, slowSteps(tc.times, tc.typical))
		})
	}
}

func TestLandingNamesSlowStep(t *testing.T) {
	t.Parallel()

	// The steps of the test take less than a minute. So a median of less
	// than zero makes a step slow.
	tests := map[string]struct {
		times map[string]float64
		want  string
	}{
		"a slow check":  {times: map[string]float64{stepCheck: -100, stepCommit: 3000}, want: stepCheck},
		"a slow commit": {times: map[string]float64{stepCheck: 3000, stepCommit: -100}, want: stepCommit},
		"no slow step":  {times: map[string]float64{stepCheck: 3000, stepCommit: 3000}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0", "--check", recordRun)
			l.edit(func(st *state) {
				st.Landings = []landingRecord{{Ref: otherRef, Result: codeOK, Times: tc.times}}
			})

			out := l.land()
			l.assertLanded(out)
			assert.True(t, strings.HasPrefix(out.lines[0], "TIMES "), out.stdout)

			slow := strings.Join(out.lines[1:out.at()-1], "\n")
			if tc.want == "" {
				assert.Empty(t, slow)

				return
			}

			assert.Regexp(
				t,
				`^SLOW the `+tc.want+` took \d+s, more than twice its median of -100s\. Find the cause before`+
					` you start another landing\. [^\n]*$`,
				slow,
			)
		})
	}
}
