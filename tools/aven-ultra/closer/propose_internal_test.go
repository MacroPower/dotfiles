package closer

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

const (
	// releaseBranch is a branch that a run lands on in place of main.
	releaseBranch = "release/v1"

	// trackedMain is the remote-tracking ref of main.
	trackedMain = "refs/remotes/origin/main"

	// landedByMerge is what the merged command prints for the last merge of
	// the task ref.
	landedByMerge = ref + " landed\nACTION Run aven-ultra close next, because the merge frees the files of the task and" +
		" each task that comes after it.\n"

	// runEnded is the line of the status command for a run that has ended.
	runEnded = "ended: no task is pending, inflight, approved, or proposed"
)

// switchTo creates a branch with one commit that main lacks, and it checks
// out that branch in the main checkout.
func (f *fixture) switchTo(branch string) {
	f.t.Helper()
	f.git(f.repo, "switch", "-q", "-c", branch)
	f.git(f.repo, "commit", "-q", "--allow-empty", "-m", "branch")
}

// heads returns each local branch of a repository with its commit.
func (f *fixture) heads(repo string) []string {
	f.t.Helper()

	return strings.Fields(f.git(repo, "for-each-ref", "--format=%(refname:lstrip=2)=%(objectname)", "refs/heads"))
}

// shell runs a command in a shell, as the caller of the program does with a
// command that an output names.
func (f *fixture) shell(dir, command string) {
	f.t.Helper()

	cmd := exec.CommandContext(f.t.Context(), "/bin/sh", "-c", command)
	cmd.Dir = dir

	cmd.Env = append(gitEnv(), "PATH="+systemPath)

	out, err := cmd.CombinedOutput()
	require.NoError(f.t, err, string(out))
}

// proposal returns the result of a landing that proposes the task ref on a
// branch.
func (f *fixture) proposal(head string) string {
	f.t.Helper()

	return fmt.Sprintf("PR head=%s base=main path=%s", head, f.clone())
}

// assertProposed checks that a landing without a check printed only its
// ACTION line and a result.
func (f *fixture) assertProposed(l *landed, want string) {
	f.t.Helper()
	require.Zero(f.t, l.status, l.stdout+l.stderr)
	assert.Equal(f.t, want, l.result())
	assert.NotEmpty(f.t, l.action())
	assert.Len(f.t, l.lines, 2)
	assert.Equal(f.t, stateProposed, f.task(ref).State)
}

// newProposal returns a run with the target pr whose landing proposed the
// task ref.
func newProposal(t *testing.T) *landingFixture {
	t.Helper()

	l := newLanding(t, "exit 0", "--target", "pr")
	l.assertProposed(l.land(), l.proposal(prHead))

	return l
}

// assertMerged checks that the task ref landed, that aven has it done, and
// that the work clone lost its branch.
func (f *fixture) assertMerged() {
	f.t.Helper()
	assert.Equal(f.t, stateLanded, f.task(ref).State)
	assert.Equal(f.t, []string{"main"}, f.branches(f.clone()))
	assert.Equal(f.t, statusDone, f.db().Tasks[ref].Status)
}

func TestInitRecordsTarget(t *testing.T) {
	t.Parallel()

	const proposes = "%s, with a pull request against %s for each task"

	tests := map[string]struct {
		checkout string
		target   string
		base     string
		want     string
		flags    []string
	}{
		"the default": {checkout: "main", target: "main", base: "main", want: "main"},
		"a branch": {
			checkout: releaseBranch, flags: []string{"--target", releaseBranch}, target: releaseBranch,
			base: releaseBranch, want: releaseBranch,
		},
		"pull requests": {
			checkout: "main", flags: []string{"--target", "pr"}, target: "pr", base: "main",
			want: fmt.Sprintf(proposes, "pr", "main"),
		},
		"pull requests while the main checkout has another branch": {
			checkout: releaseBranch, flags: []string{"--target", "pr"}, target: "pr", base: "main",
			want: fmt.Sprintf(proposes, "pr", "main"),
		},
		"pull requests against a branch": {
			checkout: "main", flags: []string{"--target", "pr:" + releaseBranch}, target: "pr:" + releaseBranch,
			base: releaseBranch, want: fmt.Sprintf(proposes, "pr:"+releaseBranch, releaseBranch),
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newGitFixture(t)
			f.git(f.repo, "branch", releaseBranch)
			f.git(f.repo, "switch", "-q", tc.checkout)

			assert.Contains(t, f.init(tc.flags...), " target="+tc.target+" base="+tc.base+" ")
			assert.Equal(t, tc.target, f.state().Config.Target)
			assert.Equal(t, tc.base, f.state().Config.Base)
			assert.Equal(t, []string{tc.want}, f.status("target"))
		})
	}
}

func TestInitRefusesTargetThatRunCannotLandOn(t *testing.T) {
	t.Parallel()

	const forms = "give a branch, pr, or pr:BRANCH"

	tests := map[string]struct {
		flags    []string
		want     []string
		detached bool
	}{
		"the default while the main checkout has another branch": {
			want: []string{"the branch main", "has trunk checked out", "--target"},
		},
		"a branch that the main checkout has not checked out": {
			flags: []string{"--target", releaseBranch},
			want:  []string{"the branch " + releaseBranch, "has trunk checked out", "--target"},
		},
		"a detached HEAD": {
			detached: true, flags: []string{"--target", releaseBranch},
			want: []string{"the branch " + releaseBranch, "has a detached HEAD"},
		},
		"pull requests against a branch that the repository lacks": {
			flags: []string{"--target", "pr"},
			want:  []string{"the repository has no branch main", "--target pr:BRANCH"},
		},
		"pull requests against a branch without a name": {
			flags: []string{"--target", "pr:"}, want: []string{forms, `"pr:"`},
		},
		"a target without a name": {flags: []string{"--target", ""}, want: []string{forms, `""`}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newGitFixture(t)
			f.git(f.repo, "branch", "-m", "main", "trunk")
			f.git(f.repo, "branch", releaseBranch)

			if tc.detached {
				f.git(f.repo, "switch", "-q", "--detach")
			}

			refusal := f.refused(append([]string{"init", "--run", f.run}, tc.flags...)...)
			for _, text := range tc.want {
				assert.Contains(t, refusal, text)
			}

			assert.False(t, has(f.run))
			assert.Contains(t, f.refused("status"), "no run found")
		})
	}
}

func TestInitHelpNamesTargets(t *testing.T) {
	t.Parallel()

	help := strings.Join(strings.Fields(newFixture(t).cmd("init", "--help")), " ")
	assert.Contains(t, help, "--target TARGET")
	assert.Contains(t, help, "which the main checkout must have checked out")
	assert.Contains(t, help, "pr:BRANCH as a pull request against BRANCH")
	assert.Contains(t, help, "The default is main")
}

func TestInitChecksMainCheckoutForBranchTarget(t *testing.T) {
	t.Parallel()

	f := newGitFixture(t)
	file := f.write("f\n", f.repo, "untracked.txt")

	refusal := f.refused("init", "--run", f.run)
	assert.Contains(t, refusal, "the main checkout holds uncommitted changes")
	assert.Contains(t, refusal, "the result DIRTY")
	assert.Contains(t, strings.Split(refusal, "\n"), "?? untracked.txt")
	assert.False(t, has(f.run))
	assert.Contains(t, f.refused("status"), "no run found")

	// A landing that proposes a pull request leaves the main checkout alone.
	_, out := f.replaceRun("pulls", "--target", "pr", "--force")
	assert.Contains(t, out, "run="+filepath.Join(f.tmp, "pulls")+" ")

	require.NoError(t, os.Remove(file))
	assert.Contains(t, f.init("--force"), "run="+f.run+" ")
}

func TestInitComparesBaseOfPullRequestsWithUpstream(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		flags []string

		// local is how many commits of main the remote lacks.
		local   int
		follows bool

		// want is the count in the refusal, or an empty text when init takes
		// the run.
		want string
	}{
		"the remote holds each commit": {follows: true, flags: []string{"--target", "pr"}},
		"the remote lacks a commit": {
			follows: true, local: 1, flags: []string{"--target", "pr"}, want: "1 commit",
		},
		"the remote lacks two commits": {
			follows: true, local: 2, flags: []string{"--target", "pr:main"}, want: "2 commits",
		},
		"a base branch that follows no remote branch": {local: 1, flags: []string{"--target", "pr"}},

		// A landing on a branch pushes nothing.
		"a branch target": {follows: true, local: 1},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newGitFixture(t)

			if tc.follows {
				f.git(f.repo, "remote", "add", "origin", "https://example.invalid/app.git")
				f.git(f.repo, "update-ref", trackedMain, "main")
				f.git(f.repo, "config", "branch.main.remote", "origin")
				f.git(f.repo, "config", "branch.main.merge", "refs/heads/main")
			}

			var local []string

			for n := range tc.local {
				subject := fmt.Sprintf("local %d", n)
				f.git(f.repo, "commit", "-q", "--allow-empty", "-m", subject)

				local = append([]string{f.git(f.repo, "log", "-1", "--format=%h %s")}, local...)
			}

			if tc.want != "" {
				refusal := f.refused(append([]string{"init", "--run", f.run}, tc.flags...)...)
				assert.Contains(t, refusal, "That branch holds "+tc.want+" that its upstream branch origin/main lacks")
				assert.Contains(t, refusal, ":\n"+strings.Join(local, "\n")+"\nPush main, or fetch origin/main")
				assert.False(t, has(f.run))

				// A push gives the remote the commits.
				f.git(f.repo, "update-ref", trackedMain, "main")
			}

			assert.Equal(t, !tc.follows, strings.Contains(
				f.init(tc.flags...), "init did not compare main with a remote branch",
			))
		})
	}
}

func TestLandingCommitsForStateWithoutTarget(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0")
	l.dropKeys("config.target")
	assert.Equal(t, []string{"main"}, l.status("target"))
	l.assertLanded(l.land())
}

func TestLandingCommitsOnBranchTarget(t *testing.T) {
	t.Parallel()

	f := newGitFixture(t)
	f.switchTo(releaseBranch)

	l := f.ready("exit 0", "--target", releaseBranch)
	main := l.git(l.repo, "rev-parse", "main")

	// The task branch starts from the target.
	assert.Equal(t, "wip\nbranch", l.git(l.clone(), "log", "--format=%s", main+"..task/"+ref))

	l.addOther(map[string]any{"after": []string{ref}})

	out := l.land("--next")
	require.Zero(t, out.status, out.stdout+out.stderr)
	assert.Equal(t, subject+"\nbranch\ninit", l.git(l.repo, "log", "--format=%s", releaseBranch))
	assert.Equal(t, main, l.git(l.repo, "rev-parse", "main"))

	started := l.launches(out.after())
	require.Len(t, started, 1)
	assert.Equal(t, releaseBranch, started[0].Base)
	assert.False(t, started[0].PR)
	assert.Equal(t, "task/"+otherRef, started[0].Task.Branch)
	assert.Equal(t, l.git(l.repo, "rev-parse", releaseBranch), l.git(started[0].Task.Worktree, "rev-parse", "HEAD"))
}

func TestLandingFailsWhileMainCheckoutHasAnotherBranch(t *testing.T) {
	t.Parallel()

	f := newGitFixture(t)
	f.switchTo(releaseBranch)

	l := f.ready("exit 0", "--target", releaseBranch)
	release := l.git(l.repo, "rev-parse", releaseBranch)
	l.git(l.repo, "switch", "-q", "main")

	out := l.land()
	l.assertFailed(out, codeNotBase)
	assert.Equal(t, []string{"the main checkout is not on " + releaseBranch}, out.detail())
	assert.Equal(t, release, l.git(l.repo, "rev-parse", releaseBranch))
}

func TestLandingProposesPullRequest(t *testing.T) {
	t.Parallel()

	for name, checkout := range map[string]string{
		"the main checkout on the base branch": "", "another branch with an untracked file": "work",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newGitFixture(t)
			if checkout != "" {
				f.switchTo(checkout)
			}

			// The commit hook fails, so a landing that commits fails too.
			l := f.ready("exit 1", "--target", "pr")

			if checkout != "" {
				l.write("u\n", l.repo, "untracked.txt")
			}

			mainHeads, cloneHeads := l.heads(l.repo), l.heads(l.clone())
			for n, head := range cloneHeads {
				cloneHeads[n] = strings.Replace(head, attemptBranch+"=", prHead+"=", 1)
			}

			l.assertProposed(l.land(), l.proposal(prHead))

			// Neither repository gained a commit, and the landing renamed the
			// task branch.
			assert.Equal(t, mainHeads, l.heads(l.repo))
			assert.ElementsMatch(t, cloneHeads, l.heads(l.clone()))
			assert.Equal(t, "wip", l.git(l.clone(), "log", "--format=%s", "main.."+prHead))
			assert.False(t, has(l.wt))
			assert.Equal(t, prHead, l.task(ref).Branch)
			assert.Equal(t, []string{ref + " active"}, l.edits())

			status := strings.Split(l.cmd("status"), "\n")
			assert.Contains(t, status,
				"proposed "+ref+" waits for the push of "+prHead+" and its pull request | t")
			assert.NotContains(t, status, runEnded)
		})
	}
}

func TestLandingChecksPullRequest(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		check  string
		state  string
		branch string
		passes bool
	}{
		"a check that passes": {check: "exit 0", passes: true, state: stateProposed, branch: prHead},
		"a check that fails":  {check: "exit 1", state: stateApproved, branch: attemptBranch},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0", "--target", "pr", "--check", tc.check)

			out := l.land()
			if tc.passes {
				require.Zero(t, out.status, out.stdout+out.stderr)
				assert.Equal(t, l.proposal(prHead), out.result())
			} else {
				l.assertFailed(out, codeCheckFail)
			}

			assert.Regexp(t, `^TIMES check=\S+$`, out.lines[out.at()-2])
			assert.Equal(t, tc.state, l.task(ref).State)
			assert.Contains(t, l.branches(l.clone()), tc.branch)

			// A failed landing keeps the worktree for the next one.
			assert.Equal(t, !tc.passes, has(l.wt))

			// The medians count a landing that proposed its task.
			assert.Equal(t, tc.passes, len(l.status("median landing")) == 1)
		})
	}
}

func TestPullRequestBranchName(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		message string
		want    string
		taken   []string
	}{
		"a type and a scope": {
			message: "fix(mcp): retry a timeout\n\nThe body.\n", want: "fix/retry-a-timeout",
		},
		"a breaking change":         {message: "feat!: drop the v1 API\n", want: "feat/drop-the-v1-api"},
		"a subject without a type":  {message: "Add a file\n", want: prHead},
		"a type that opens no name": {message: "deps: bump the parser\n", want: "feat/deps-bump-the-parser"},
		"a subject of more than 50 characters": {
			message: "fix: keep the summary and the notes of a relaunched task in its file\n",
			want:    "fix/keep-the-summary-and-the-notes-of-a-relaunched",
		},
		"a subject without a word":        {message: "fix: ...\n", want: "fix/change"},
		"a blank line before the subject": {message: "\nfix: retry\n", want: "fix/retry"},
		"a branch with the name":          {message: subject, taken: []string{prHead}, want: prHead + "-2"},
		"a branch below the name":         {message: subject, taken: []string{prHead + "/part"}, want: prHead + "-2"},
		"branches with the name and the next name": {
			message: subject, taken: []string{prHead + "-2", prHead}, want: prHead + "-3",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, prBranch(tc.message, tc.taken))
		})
	}
}

func TestLandingNamesFreeBranch(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--target", "pr")

	// The work clone holds each local branch, and a fetch in the main
	// checkout creates each remote branch.
	l.git(l.clone(), "branch", prHead, "main")
	l.git(l.repo, "update-ref", "refs/remotes/origin/"+prHead+"-2", "main")

	l.assertProposed(l.land(), l.proposal(prHead+"-3"))
	assert.Contains(t, l.branches(l.clone()), prHead+"-3")
	assert.Equal(t, prHead+"-3", l.task(ref).Branch)
}

func TestBranchNamedAfterTypeBlocksLanding(t *testing.T) {
	t.Parallel()

	for name, local := range map[string]bool{"refs/heads/feat": true, "refs/remotes/origin/feat": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0", "--target", "pr", "--check", recordRun)

			at := l.repo
			if local {
				at = l.clone()
			}

			l.git(at, "update-ref", name, "main")

			out := l.land()
			l.assertFailed(out, codeBranchTaken)
			assert.Contains(t, out.lines[0], "a local branch or a remote branch has the name feat")
			assert.Contains(t, out.lines[0], "So feat blocks the branch "+prHead)
			assert.Equal(t, "Ask the user whether to rename or delete the branch feat, and land again after the user"+
				" does.", out.action())

			// The landing stops before the check.
			assert.False(t, has(l.ran))
			assert.Equal(t, stateApproved, l.task(ref).State)
			assert.Contains(t, l.branches(l.clone()), attemptBranch)
			assert.True(t, has(l.wt))

			l.git(at, "update-ref", "-d", name)

			out = l.land()
			assert.Equal(t, l.proposal(prHead), out.result())
			assert.Zero(t, out.status)
		})
	}
}

func TestBranchTakenDuringCheck(t *testing.T) {
	t.Parallel()

	// Only the first check creates the branch.
	l := newLanding(t, "exit 0", "--target", "pr", "--check",
		`test -e "$RAN" || { touch "$RAN"; git branch `+prHead+`; }`)

	out := l.land()
	l.assertFailed(out, codeBranchTaken)
	assert.Contains(t, out.lines[0], "a branch named '"+prHead+"' already exists")
	assert.Equal(t, "Another command created a branch with the name of the pull request branch during the check. Land"+
		" again, and the next landing names a free branch.", out.action())
	assert.Equal(t, stateApproved, l.task(ref).State)
	assert.Empty(t, l.task(ref).Branch)
	assert.Contains(t, l.branches(l.clone()), attemptBranch)
	assert.True(t, has(l.wt))

	out = l.land()
	assert.Zero(t, out.status)
	assert.Equal(t, l.proposal(prHead+"-2"), out.result())
}

func TestLandingMergesBaseIntoPullRequest(t *testing.T) {
	t.Parallel()

	for name, file := range map[string]string{"another file": "b.txt", "the file of the task": changedFile} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0", "--target", "pr")
			l.commitFile(l.repo, file, "b\n", "the base branch moves")

			main := l.git(l.repo, "rev-parse", "main")

			out := l.land()
			assert.Equal(t, main, l.git(l.repo, "rev-parse", "main"))

			if file == changedFile {
				assert.Equal(t, failedStatus, out.status)
				assert.Equal(t, codeConflict, out.result())
				assert.Equal(t, []string{changedFile}, out.detail())
				assert.Equal(t, stateApproved, l.task(ref).State)
				assert.Contains(t, l.branches(l.clone()), attemptBranch)

				return
			}

			// The default message of a merge names the task branch, whose
			// name holds the task ref.
			l.assertProposed(out, l.proposal(prHead))
			assert.Equal(t, "Merge branch 'main'", l.git(l.clone(), "log", "-1", "--format=%B", prHead))
			assert.Empty(t, l.git(l.clone(), "log", "--format=%s", prHead+"..main"))
		})
	}
}

func TestLandingRefusesTaskRefInPublishedCommit(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--target", "pr", "--check", recordRun)
	l.git(l.wt, "commit", "-q", "--allow-empty", "-m", "wip\n\nFor "+ref+".")

	named := l.git(l.wt, "log", "-1", "--format=%h %s")

	out := l.land()
	l.assertFailed(out, codeLogHasRef)
	assert.Equal(t, []string{named}, out.detail())
	assert.False(t, has(l.ran))
	assert.Equal(t, stateApproved, l.task(ref).State)

	message := subject + "\n\nAdd a file to the repository."
	file := l.write(message+"\n", l.taskDir(ref), "msg.txt")
	command := "cd " + l.wt + ` && git reset --soft "$(git merge-base main HEAD)" && git commit -q --no-verify -F ` + file
	require.Contains(t, out.action(), ": "+command+". Then land again.")

	// The command puts one commit with the message of the task in place of
	// the commits of the branch.
	l.shell(l.tmp, command)

	out = l.land()
	assert.Zero(t, out.status)
	assert.Equal(t, l.proposal(prHead), out.result())
	assert.Equal(t, message, l.git(l.clone(), "log", "--format=%B", "main.."+prHead))
}

func TestLandingCommitsBranchWhoseMessageHoldsTaskRef(t *testing.T) {
	t.Parallel()

	// The squash drops the messages of the task branch.
	l := newLanding(t, "exit 0")
	l.git(l.wt, "commit", "-q", "--allow-empty", "-m", "For "+ref)
	l.assertLanded(l.land())
}

func TestLandingProposesNoEmptyChange(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--target", "pr", "--check", recordRun)
	l.git(l.wt, "rm", "-q", changedFile)
	l.git(l.wt, "commit", "-q", "-m", "undo")

	l.assertFailed(l.land(), codeEmpty)
	assert.False(t, has(l.ran))
	assert.Equal(t, stateApproved, l.task(ref).State)
	assert.Contains(t, l.branches(l.clone()), attemptBranch)
}

func TestProposalStartsOnlyTasksThatDoNotWaitForMerge(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		row    map[string]any
		flags  []string
		starts bool
	}{
		"a task that waits for the slot": {flags: []string{"--limit", "1"}, starts: true},
		"a task that waits for a file of the proposed task": {
			row: map[string]any{"files": []string{changedFile}},
		},
		"a task that waits for the proposed task": {row: map[string]any{"after": []string{ref}}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLanding(t, "exit 0", append([]string{"--target", "pr"}, tc.flags...)...)
			l.addOther(tc.row)
			assert.Empty(t, l.next())

			out := l.land("--next")
			assert.Zero(t, out.status)
			assert.Equal(t, l.proposal(prHead), out.result())

			if tc.starts {
				assert.Equal(t, []string{otherRef}, l.refsOf(out.after()))

				return
			}

			assert.Empty(t, l.refsOf(out.after()))
			assert.Empty(t, l.next())

			l.bringIn(prHead, "squash")
			l.cmd("merged", ref)

			// The task starts from the base branch, which holds the change.
			assert.Equal(t, []string{otherRef}, l.next())
			assert.True(t, has(l.worktree(otherRef), changedFile))
		})
	}
}

func TestLandingProposesTaskWhoseWorktreeGitKeeps(t *testing.T) {
	t.Parallel()

	// The path of the worktree needs quotes in a shell.
	f := newGitFixture(t)
	odd := filepath.Join(f.tmp, "a b'$(c)")
	f.env[runs.Dir] = odd
	require.NoError(t, os.Mkdir(odd, 0o755))
	require.NoError(t, os.Symlink(odd, filepath.Join(f.tmp, "runs")))

	l := f.ready("exit 0", "--target", "pr", "--limit", "1")
	clone := filepath.Join(filepath.Dir(l.wt), "repo.git")
	require.True(t, strings.HasPrefix(clone, odd), clone)
	l.addOther(nil)

	// git does not remove a locked worktree.
	l.git(clone, "worktree", "lock", l.wt)

	out := l.land("--next")
	assert.Equal(t, 1, out.status)
	assert.Equal(t, "PR head="+prHead+" base=main path="+clone, out.result())

	reports := out.failures()
	require.Len(t, reports, 1)

	command := reports[0].command
	assert.Equal(t, proc.Join("git", "worktree", "remove", "--force", l.wt), command)
	assert.Contains(t, reports[0].err, "locked")
	assert.Equal(
		t,
		"The landing proposed the task, but its worktree still exists. Repair the cause of the error, and run"+
			" the git command again.",
		reports[0].left,
	)

	quoted := proc.Quote(l.wt)
	want := "git did not remove the worktree " + l.wt + ". Repair the cause that the error of git names, and run git" +
		" worktree remove --force " + quoted + " again in the clone " + clone + ". When git then answers that " + l.wt +
		" is not a working tree, delete the directory with rm -rf " + quoted + ". Until the worktree goes, aven-ultra" +
		" close merged " + ref + " fails, because the worktree has the branch " + prHead + " checked out, and git" +
		" deletes no such branch. Start one agent per object"
	assert.True(t, strings.HasPrefix(out.action(), want), out.action())
	assert.Equal(t, []string{otherRef}, l.refsOf(out.after()))

	before := l.task(ref)
	assert.Equal(t, stateProposed, before.State)
	assert.Equal(t, prHead, before.Branch)
	assert.True(t, has(l.wt))

	// The worktree keeps the branch, so the merged command changes nothing.
	l.bringIn(prHead, "squash")

	refusal := l.refused("merged", ref)
	assert.Contains(t, refusal, "git cannot delete the branch "+prHead)
	assert.Contains(t, refusal, "did not remove its worktree "+l.wt)
	assert.Contains(t, refusal, "Remove the worktree with "+command+" in the")
	assert.NotContains(t, refusal, "Check out another branch there")
	assert.Equal(t, before, l.task(ref))
	assert.NotContains(t, l.edits(), ref+" done")

	// The command of the report works in a shell after the repair.
	l.git(clone, "worktree", "unlock", l.wt)
	l.shell(clone, command)
	assert.False(t, has(l.wt))
	l.cmd("merged", ref)
	assert.Equal(t, stateLanded, l.task(ref).State)
	assert.NotContains(t, l.branches(clone), prHead)
	assert.Contains(t, l.edits(), ref+" done")
}

func TestLandingProposesTaskWhoseWorktreeGitRemovesInPart(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--target", "pr")
	l.removeInPart()

	out := l.land()
	assert.Equal(t, 1, out.status)
	assert.Equal(t, l.proposal(prHead), out.result())

	reports := out.failures()
	require.Len(t, reports, 1)
	assert.Equal(t, "git worktree remove --force "+l.wt, reports[0].command)
	assert.Contains(t, reports[0].err, "Permission denied")
	assert.Equal(t, "The landing proposed the task, and git no longer lists its worktree, but the directory of the"+
		" worktree still exists. Repair the cause of the error, and delete the directory.", reports[0].left)
	assert.Equal(
		t,
		"git deleted its record of the worktree "+l.wt+", but the directory stays. Repair the cause that the"+
			" error of git names, and delete the directory with rm -rf "+l.wt+". Run aven-ultra close next, which starts each"+
			" task that this landing lets start. Then push the branch "+prHead+" and open its pull request, as "+
			l.reference("pull-requests.md")+" says.",
		out.action(),
	)
	assert.True(t, has(l.wt))
	assert.NotContains(t, l.git(l.clone(), "worktree", "list", "--porcelain"), l.wt)

	before := l.task(ref)
	assert.Equal(t, stateProposed, before.State)
	assert.Equal(t, prHead, before.Branch)

	// The directory does not keep the branch, so the error names the worktree that
	// does.
	second := filepath.Join(l.tmp, "second")
	l.git(l.clone(), "worktree", "add", "-q", second, prHead)
	l.bringIn(prHead, "squash")

	refusal := l.refused("merged", ref)
	assert.Contains(t, refusal, "git cannot delete the branch "+prHead)
	assert.Contains(t, refusal, second)
	assert.Contains(t, refusal, "Check out another branch there")
	assert.NotContains(t, refusal, "did not remove its worktree")
	assert.Equal(t, before, l.task(ref))

	l.git(l.clone(), "worktree", "remove", second)
	l.cmd("merged", ref)
	l.assertMerged()
}

func TestOpenedRecordsPullRequest(t *testing.T) {
	t.Parallel()

	l := newProposal(t)
	assert.Equal(t, ref+" proposed "+pullURL+"\nACTION Tell the user that "+pullURL+" waits for its merge. After it"+
		" merges, take the merge steps of "+l.reference("pull-requests.md")+".\n", l.cmd("opened", ref, pullURL))
	assert.Equal(t, pullURL, l.task(ref).PR)
	assert.Equal(t, []string{"waits for the merge of " + pullURL + " | t"},
		prefixed(l.cmd("status"), "proposed "+ref+" "))
}

func TestPullRequestCommandsTakeOnlyProposedTask(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.running("--target", "pr")

	before := f.state()

	for name, rest := range map[string][]string{"opened": {pullURL}, "merged": {"--force"}} {
		refusal := f.refused(append([]string{name, ref}, rest...)...)
		assert.Contains(t, refusal, ref+" is inflight")
		assert.Contains(t, refusal, "the "+name+" command takes only a proposed task")
		assert.Contains(t, f.refused(append([]string{name, otherRef}, rest...)...), "unknown task "+otherRef)
	}

	assert.Equal(t, before, f.state())
}

func TestMergedLandsTask(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// how is the kind of the merge, as bringIn takes it.
		how string

		// moved says whether main gained another commit before the merge, and
		// later says whether a commit after the merge changed its lines. A
		// merge of the branch into main then has a conflict.
		moved bool
		later bool
	}{
		"one squashed commit":            {how: "squash", moved: true},
		"a merge commit":                 {how: "merge", moved: true},
		"rebased commits":                {how: "rebase", moved: true},
		"a fast-forward":                 {how: "ff"},
		"a change after a squash":        {how: "squash", later: true},
		"a change after a merge commit":  {how: "merge", later: true},
		"a change after rebased commits": {how: "rebase", moved: true, later: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newProposal(t)

			if tc.moved {
				l.commitFile(l.repo, "b.txt", "b\n", "another change")
			}

			l.bringIn(prHead, tc.how)

			if tc.later {
				l.commitFile(l.repo, changedFile, "later\n", "a later change")
			}

			assert.Equal(t, landedByMerge, l.cmd("merged", ref))
			l.assertMerged()
			assert.Contains(t, strings.Split(l.cmd("status"), "\n"), runEnded)
		})
	}
}

func TestMergedRefusesBaseWithoutChange(t *testing.T) {
	t.Parallel()

	l := newProposal(t)
	before := l.state()

	// The base branch first does not move. Then it gains another change, and
	// at last it gains other content in the file of the task.
	for _, file := range []string{"", "b.txt", changedFile} {
		if file != "" {
			l.commitFile(l.repo, file, "b\n", "write "+file)
		}

		refusal := l.refused("merged", ref)
		assert.Contains(t, refusal, "main lacks the change of "+ref)
		assert.Contains(t, refusal, "--force")
		assert.Equal(t, before, l.state())
		assert.Contains(t, l.branches(l.clone()), prHead)
		assert.Equal(t, []string{ref + " active"}, l.edits())
	}

	l.cmd("merged", ref, "--force")
	l.assertMerged()
}

func TestMergedLandsTaskWithoutBranch(t *testing.T) {
	t.Parallel()

	l := newProposal(t)
	l.git(l.clone(), "branch", "-q", "-D", prHead)
	l.cmd("merged", ref)
	l.assertMerged()
}

func TestMergedChangesNothingWhileBranchIsCheckedOut(t *testing.T) {
	t.Parallel()

	l := newProposal(t)
	l.bringIn(prHead, "squash")

	before, review := l.state(), filepath.Join(l.tmp, "review")
	l.git(l.clone(), "worktree", "add", "-q", review, prHead)

	refusal := l.refused("merged", ref)
	assert.Contains(t, refusal, "git cannot delete the branch "+prHead)
	assert.Contains(t, refusal, "the command changed nothing")
	assert.Contains(t, refusal, "Check out another branch there")
	assert.Equal(t, []string{ref + " active"}, l.edits())
	assert.Equal(t, before, l.state())
	assert.Contains(t, l.branches(l.clone()), prHead)

	l.git(review, "switch", "-q", "--detach")
	l.cmd("merged", ref)
	l.assertMerged()
}

func TestMergedDeletesScratchDirectory(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--target", "pr")
	scratch := l.addScratch()

	// The proposed task can still get a relaunch.
	l.assertProposed(l.land(), l.proposal(prHead))
	assert.True(t, has(scratch, "cache", "go.mod"))

	l.bringIn(prHead, "squash")
	l.cmd("merged", ref)
	l.assertScratchDeleted(scratch)
}

func TestSetRemovesWorkOfRelaunchedProposal(t *testing.T) {
	t.Parallel()

	for state, branches := range map[string][]string{stateClosed: {"main"}, stateNoted: {prHead, "main"}} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()

			l := newProposal(t)
			relaunched := l.one(l.cmd("args", ref, "--sync", "a conflict"))

			// The task does not record a pull request before the opened command.
			assert.Empty(t, relaunched.Task.PR)
			assert.True(t, has(l.wt))

			assert.Equal(t, ref+" "+state+"\n", l.set(ref, state))
			assert.False(t, has(l.wt))
			assert.Equal(t, branches, l.branches(l.clone()))
		})
	}
}

func TestLandRefusesProposedTask(t *testing.T) {
	t.Parallel()

	l := newProposal(t)
	before := l.state()

	refusal := l.refused("land", ref)
	assert.Contains(t, refusal, ref+" is proposed")
	assert.Contains(t, refusal, "merged command")
	assert.Contains(t, refusal, "args command")
	assert.Equal(t, before, l.state())
}

func TestQueuedLandingLeavesTaskProposed(t *testing.T) {
	t.Parallel()

	l := newLanding(t, "exit 0", "--target", "pr", "--check", holdStep)
	first, second := l.landTwice()

	assert.Zero(t, first.status, first.stderr)
	assert.Equal(t, l.proposal(prHead), first.result())
	assert.Equal(t, 1, second.status)

	// The empty output shows that the queued landing did not run next.
	assert.Empty(t, second.stdout)
	assert.Contains(t, second.stderr, ref+" is proposed")
	assert.Contains(t, second.stderr, "merged command")
	assert.Equal(t, stateProposed, l.task(ref).State)
	assert.Equal(t, prHead, l.task(ref).Branch)
	assert.Equal(t, []string{prHead, "main"}, l.branches(l.clone()))
}

func TestRelaunchKeepsBranchAndPullRequest(t *testing.T) {
	t.Parallel()

	l := newProposal(t)
	l.cmd("opened", ref, pullURL)

	relaunched := l.one(l.cmd("args", ref, "--sync", "the pull request has a conflict"))
	assert.True(t, relaunched.PR)
	assert.Equal(t, prHead, relaunched.Task.Branch)
	assert.Equal(t, pullURL, relaunched.Task.PR)
	assert.Equal(t, prHead, l.git(l.wt, "branch", "--show-current"))
	assert.Equal(t, stateInflight, l.task(ref).State)

	// The sync agent adds a commit and changes the subject.
	l.commitFile(l.wt, "b.txt", "b\n", "sync")

	change := l.git(l.wt, "rev-parse", "HEAD")
	l.write("fix: sync the file\n", l.taskDir(ref), "msg.txt")

	l.assertProposed(l.land(), l.proposal(prHead)+" pr="+pullURL)
	assert.Equal(t, []string{prHead, "main"}, l.branches(l.clone()))
	assert.Equal(t, change, l.git(l.clone(), "rev-parse", prHead))
	assert.Equal(t, pullURL, l.task(ref).PR)

	// The pull request lacks the commit until the push, which the opened
	// command records.
	waits := func() []string { return prefixed(l.cmd("status"), "proposed "+ref+" ") }
	assert.Equal(t, []string{"waits for the push of " + prHead + " to the pull request " + pullURL + " | t"}, waits())
	l.cmd("opened", ref, pullURL)
	assert.Equal(t, []string{"waits for the merge of " + pullURL + " | t"}, waits())
}

func TestRetryOfNotedTaskNamesClosedPullRequest(t *testing.T) {
	t.Parallel()

	l := newProposal(t)
	l.cmd("opened", ref, pullURL)
	l.set(ref, stateNoted)
	assert.Equal(t, prHead, l.one(l.cmd("args", ref)).Task.Branch)
	l.commitFile(l.wt, "b.txt", "b\n", "retry")
	l.assertProposed(l.land(), l.proposal(prHead)+" pr="+pullURL)

	// The new pull request replaces the closed one.
	const replacement = "https://github.com/example/app/pull/8"

	l.cmd("opened", ref, replacement)
	assert.Equal(t, replacement, l.task(ref).PR)
	assert.Equal(t, []string{"waits for the merge of " + replacement + " | t"},
		prefixed(l.cmd("status"), "proposed "+ref+" "))
}

func TestNewRunTakesProposedTask(t *testing.T) {
	t.Parallel()

	f := newGitFixture(t)
	f.session = "first"

	l := f.ready("exit 0", "--target", "pr")
	l.assertProposed(l.land(), l.proposal(prHead))
	l.cmd("opened", ref, pullURL)

	before := l.state()

	l.changeSkill("SKILL.md")

	later := l.in("second")
	second := filepath.Join(l.tmp, "second")

	// The pull request of the task remains open beside the commit of a run
	// whose landings commit.
	for _, flags := range [][]string{{}, {"--target", "main"}} {
		refusal := later.refused(append([]string{"init", "--run", second}, flags...)...)
		for _, text := range []string{
			"has unfinished tasks of the target pr",
			"each landing of that run proposes its task as a pull request. Each landing of the target main commits its" +
				" task on main instead",
			"Name the target pr to move those tasks to the new run",
			"--force",
		} {
			assert.Contains(t, refusal, text)
		}

		assert.False(t, has(second))
		assert.Equal(t, before, l.state())
	}

	// A target with the same base branch moves the tasks, whatever branch
	// the main checkout has checked out.
	l.git(l.repo, "switch", "-q", "-c", "work")

	later, out := later.replaceRun("second", "--target", "pr:main")
	assert.Contains(t, strings.Split(out, "\n"), ref+" (proposed)")
	assert.Equal(t, before.Tasks, later.state().Tasks)
	assert.Equal(t, []string{"waits for the merge of " + pullURL + " | t"},
		prefixed(later.cmd("status"), "proposed "+ref+" "))
}

// leftProposal is the record of a new run about the branch of a pull
// request that remains in an earlier run.
func leftProposal(url string) map[string]*leftWork {
	return map[string]*leftWork{ref: {Branch: prHead, PR: url}}
}

func TestNewRunCountsProposedBranchAsLeftoverWork(t *testing.T) {
	t.Parallel()

	const recorded = "the branch " + prHead + " of the pull request " + pullURL + ", 1 commit ahead of main"

	tests := map[string]struct {
		// url is the pull request that the first run records.
		url string

		// printed is what init prints about the task, and left is what a
		// refusal says about its work.
		printed string
		left    string
		flags   []string

		// noted says whether a relaunch of the task ends noted, so that the
		// first run ends.
		noted bool
	}{
		"init --force after a pull request opens": {
			url: pullURL, flags: []string{"--force"}, printed: ref + " " + prHead + " pr=" + pullURL, left: recorded,
		},

		// A caller might never have pushed a branch without a recorded pull
		// request, so the refusal claims none.
		"init --force before the push": {
			flags:   []string{"--force"},
			printed: ref + " " + prHead,
			left: "the branch " + prHead + " that a landing proposed, with no recorded pull request, 1 commit ahead of" +
				" main",
		},
		"init after the run ended with the task noted": {
			url: pullURL, noted: true, printed: ref + " " + prHead + " pr=" + pullURL, left: recorded,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newProposal(t)

			if tc.url != "" {
				l.cmd("opened", ref, tc.url)
			}

			if tc.noted {
				l.cmd("args", ref, "--sync", "a conflict")
				l.set(ref, stateNoted)
			}

			second, out := l.replaceRun("second", tc.flags...)
			assert.Contains(t, out,
				"left 1 task with the branch of a pull request in that run:\n"+tc.printed+"\n")
			assert.Equal(t, leftProposal(tc.url), second.state().Left)

			// Another init keeps the record, and it does not print a task of the run
			// that it replaces.
			f, out := l.replaceRun("third", "--force")
			assert.NotContains(t, out, "left")
			assert.Equal(t, leftProposal(tc.url), f.state().Left)

			f.triage(row(ref))

			before := f.state()

			for _, args := range [][]string{{"next"}, {"args", ref}, {"leftover", ref}} {
				refusal := f.refused(args...)
				assert.Contains(t, strings.Split(refusal, "\n"), ref+": "+tc.left)
				assert.Contains(t, refusal, "Close an open pull request with mcp__github__update_pull_request")
				assert.Contains(t, refusal, "--pr none, --pr open, --pr closed, or --pr merged")
				assert.Equal(t, tc.url == "", strings.Contains(
					refusal, "list its pull requests with mcp__github__list_pull_requests",
				))

				if args[0] != "leftover" {
					assert.Contains(t, refusal, ownWorkOnly)
					assert.Contains(t, refusal, "aven-ultra close leftover <ref>")
				}
			}

			found := prNone
			if tc.url != "" {
				assert.Contains(t, f.refused("leftover", ref, "--pr", prNone), "recorded the pull request "+pullURL)

				found = prClosed
			}

			assert.Equal(t, before, f.state())
			assert.Equal(t, []string{prHead, "main"}, f.branches(f.clone()))

			out = f.cmd("leftover", ref, "--pr", found)
			kept := f.keptBranches()
			require.Len(t, kept, 1)
			assert.Equal(t, renamedLine(prHead, kept[0], "1 commit")+"\n"+noLeftover+"\n", out)

			notes := f.notes(ref)
			assert.Equal(t, f.keptNote(prHead, kept[0]), notes[len(notes)-1])

			before.Left = map[string]*leftWork{}
			assert.Equal(t, before, f.state())

			started := f.launches(f.cmd("next"))
			require.Len(t, started, 1)
			assert.Equal(t, attemptBranch, started[0].Task.Branch)
			assert.Equal(t, []string{kept[0], "main", attemptBranch}, f.branches(f.clone()))
		})
	}
}

// leftBehind returns a second run that holds the task ref. The first run
// proposed that task, and it recorded the pull request. The second run left
// the proposal in the first run. With relaunch, the first run then started
// the task again.
func leftBehind(t *testing.T, relaunch bool) *fixture {
	t.Helper()

	l := newProposal(t)
	l.cmd("opened", ref, pullURL)

	if relaunch {
		l.cmd("args", ref, "--sync", "a conflict")
	}

	second, _ := l.replaceRun("second", "--force")
	second.addOther(map[string]any{"after": []string{ref}})

	return second
}

func TestLeftoverClosesTaskWhosePullRequestMerged(t *testing.T) {
	t.Parallel()

	const deleted = "deleted the branch " + prHead + ", whose change main holds"

	tests := map[string]struct {
		want     string
		merges   bool
		relaunch bool
	}{
		"the base branch holds the merge": {merges: true, want: deleted},
		"the worktree of a relaunch": {
			merges:   true,
			relaunch: true,
			want:     "removed the worktree WT\n" + deleted,
		},
		"the base branch lacks the change of the branch": {want: renamedLine(prHead, "NEW", "1 commit")},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := leftBehind(t, tc.relaunch)
			wt := f.worktree(ref)
			require.Equal(t, tc.relaunch, has(wt))

			if tc.merges {
				f.bringIn(prHead, "squash")
			}

			out := f.cmd("leftover", ref, "--pr", prMerged)
			kept := strings.Join(f.keptBranches(), " ")
			assert.Equal(t, strings.NewReplacer("WT", wt, "NEW", kept).Replace(tc.want)+"\n"+ref+
				" closed, because its pull request merged. The aven task is done\n", out)
			assert.False(t, has(wt))

			if tc.merges {
				assert.Equal(t, []string{"main"}, f.branches(f.clone()))
			} else {
				assert.Equal(t, []string{kept, "main"}, f.branches(f.clone()))

				notes := f.notes(ref)
				require.NotEmpty(t, notes)
				assert.Contains(t, notes[len(notes)-1], "The branch "+kept+" of the clone "+f.clone()+" holds")
				assert.Contains(t, notes[len(notes)-1], "merged, so the task is done.")
			}

			assert.Equal(t, statusDone, f.db().Tasks[ref].Status)
			assert.Equal(t, stateClosed, f.task(ref).State)
			assert.Empty(t, f.state().Left)
			assert.Equal(t, []string{otherRef}, f.next())
		})
	}
}

// The command sets the aven task to done before it deletes the branch. So a
// refusal and a failed aven command leave the work for a second run of the
// command.
func TestLeftoverOfMergedPullRequestChangesNothingOnFailure(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		block  func(f *fixture)
		repair func(f *fixture)
		want   string
	}{
		"aven fails": {
			block:  func(f *fixture) { f.fail("edit") },
			repair: func(f *fixture) { f.pass("edit") },
			want:   "aven edit " + ref + " --status done failed",
		},
		"a directory that is no worktree": {
			block: func(f *fixture) { f.write("f\n", f.worktree(ref), "file.txt") },
			repair: func(f *fixture) {
				require.NoError(f.t, os.Remove(filepath.Join(f.worktree(ref), "file.txt")))
				require.NoError(f.t, os.Remove(f.worktree(ref)))
			},
			want: "is not a git worktree",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := leftBehind(t, false)
			f.bringIn(prHead, "squash")

			before, edits := f.state(), f.edits()

			tc.block(f)
			assert.Contains(t, f.refused("leftover", ref, "--pr", prMerged), tc.want)
			assert.Equal(t, before, f.state())
			assert.Equal(t, edits, f.edits())
			assert.Equal(t, []string{prHead, "main"}, f.branches(f.clone()))

			// The directory still holds its file, because the repair fails
			// without it.
			tc.repair(f)
			f.cmd("leftover", ref, "--pr", prMerged)
			assert.Equal(t, []string{"main"}, f.branches(f.clone()))
			assert.Equal(t, stateClosed, f.task(ref).State)
		})
	}
}

func TestNewRunThatTakesTasksKeepsRecordOfProposal(t *testing.T) {
	t.Parallel()

	l := newProposal(t)
	l.cmd("opened", ref, pullURL)

	second, _ := l.in("first").replaceRun("second", "--force")
	second.triage(row(ref))
	assert.Equal(t, leftProposal(pullURL), second.state().Left)

	l.changeSkill("SKILL.md")

	third, out := l.in("second").replaceRun("third")
	assert.Contains(t, strings.Split(out, "\n"), ref+" (pending)")
	assert.NotContains(t, out, "left")
	assert.Equal(t, leftProposal(pullURL), third.state().Left)
	assert.Contains(t, third.refused("next"), "the branch "+prHead+" of the pull request "+pullURL)
}

func TestNewRunDropsRecordOfBranchThatIsGone(t *testing.T) {
	t.Parallel()

	f := leftBehind(t, false)
	assert.Equal(t, leftProposal(pullURL), f.state().Left)
	f.git(f.clone(), "branch", "-m", prHead, referenceBranch)

	third, _ := f.replaceRun("third", "--force")
	assert.Empty(t, third.state().Left)
}

func TestNewRunRecordsNoBranchOfClosedTask(t *testing.T) {
	t.Parallel()

	// The proposed task has no worktree, so set closed keeps its branch.
	l := newProposal(t)
	l.set(ref, stateClosed)
	require.Contains(t, l.branches(l.clone()), prHead)

	second, out := l.replaceRun("second", "--force")
	assert.NotContains(t, out, "left")
	assert.Empty(t, second.state().Left)
}

func TestLeftoverWorkOfTaskBranchNamesNoPullRequest(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.running("--target", "pr")

	second, _ := f.replaceRun("second", "--force")
	assert.Empty(t, second.state().Left)
	second.triage(row(ref))

	refusal := second.refused("next")
	assert.Contains(t, refusal, ownWorkOnly)
	assert.NotContains(t, refusal, "pull request")
	assert.True(t, slices.Contains(strings.Fields(refusal), attemptBranch+","), refusal)
}
