package closer

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

const (
	// theirFile is the file that the task of a [pairFixture] changes in the
	// other repository. theirHead is the pull request branch that a landing
	// names there, and theirURL is the pull request of that branch.
	theirFile = "b.txt"
	theirHead = "fix/add-the-other-file"
	theirURL  = "https://github.com/example/x/pull/3"

	// otherBase is the --repo flag of init that adds otherName.
	otherBase = otherName + "=main"

	// taskHead is the branch on which the task ref starts.
	taskHead = "task/" + ref

	// mergedTask is what the merged command prints when it lands the task.
	mergedTask = ref + " landed\nACTION Run aven-ultra close next, because the merge frees the files of the task" +
		" and each task that comes after it.\n"
)

// initOther creates the repository otherName, and it starts a run with the
// target pr that holds it. It returns the main checkout of that repository.
func (f *fixture) initOther(flags ...string) string {
	f.t.Helper()

	other := f.otherRepo()
	f.init(append([]string{"--target", "pr", "--repo", otherBase}, flags...)...)

	return other
}

// forTest returns the fixture with the test of a subtest. Both fixtures
// share every file.
func (f *fixture) forTest(t *testing.T) *fixture {
	t.Helper()

	other := *f
	other.t = t

	return &other
}

// inOther returns a triage row of the task ref that also changes files of
// the repository otherName.
func inOther(files ...string) map[string]any {
	return map[string]any{"ref": ref, "repos": map[string][]string{otherName: append([]string{}, files...)}}
}

// commitRemoval commits the removal of a file.
func (f *fixture) commitRemoval(dir, name string) {
	f.t.Helper()
	f.git(dir, "rm", "-q", name)
	f.git(dir, "commit", "-q", "--no-verify", "-m", "revert")
}

// mergePull merges a branch of a work clone into the base branch of the main
// checkout as one squashed commit, as a pull request does.
func (f *fixture) mergePull(checkout, clone, branch string) {
	f.t.Helper()
	f.git(checkout, "fetch", "-q", clone, headRefs+branch)
	f.git(checkout, "merge", "-q", "--squash", "FETCH_HEAD")
	f.git(checkout, "commit", "-q", "--no-verify", "-m", "squash")
}

// cloneOf returns the work clone of another repository of the fixture.
func (f *fixture) cloneOf(name string) string {
	f.t.Helper()

	return filepath.Join(f.workOf(name), "repo.git")
}

// holdLandings takes the landing lock of the run, as a landing does. The
// returned function gives it back.
func (f *fixture) holdLandings() func() {
	f.t.Helper()

	unlock, err := runs.Lock(filepath.Join(f.run, landLock))
	require.NoError(f.t, err)

	return unlock
}

// pairFixture is a run with the target pr and one started task, which
// changes the repository of the run and the repository otherName. Create
// one with [newPair].
type pairFixture struct {
	*fixture

	// other is the main checkout of the other repository, and theirClone is
	// its work clone.
	other      string
	theirClone string

	// own is the task of the last launch, and theirs is its entry of the
	// other repository.
	own    launchTask
	theirs launchRepo
}

// newPair starts the run of a [pairFixture]. own and theirs say whether the
// task commits a change in the repository of the run and in the other
// repository. The flags go to init.
func newPair(t *testing.T, own, theirs bool, flags ...string) *pairFixture {
	t.Helper()

	p := &pairFixture{fixture: newGitFixture(t)}
	p.other = p.initOther(flags...)
	p.triage(inOther(theirFile))
	p.launched(p.launches(p.cmd("next"))[0])

	p.theirClone = p.cloneOf(otherName)

	if own {
		p.commitFile(p.own.Worktree, changedFile, "a\n", "wip")
		p.write(subject+"\n", p.own.Dir, "msg.txt")
	}

	if theirs {
		p.commitTheirs()
	}

	return p
}

// newRelaunchedPair proposes the task of [newPair], records its pull
// requests, and starts it again. opened names each repository whose pull
// request the run records. The empty name stands for the repository of the
// run.
func newRelaunchedPair(t *testing.T, own, theirs bool, opened ...string) *pairFixture {
	t.Helper()

	p := newPair(t, own, theirs)
	require.Zero(t, p.land().status)

	for _, name := range opened {
		if name == "" {
			p.cmd("opened", ref, pullURL)
		} else {
			p.cmd("opened", ref, theirURL, "--repo", name)
		}
	}

	p.launched(p.one(p.cmd("args", ref, "--sync", "review")))

	return p
}

func (p *pairFixture) launched(l launched) {
	p.t.Helper()
	require.Len(p.t, l.Task.Repos, 1)

	p.own, p.theirs = l.Task, l.Task.Repos[0]
}

// commitTheirs commits the change of the task in the other repository, and
// it writes the message there.
func (p *pairFixture) commitTheirs() {
	p.t.Helper()
	p.commitFile(p.theirs.Worktree, theirFile, "a\n", "wip")
	p.write("fix: add the other file\n", p.theirs.Message)
}

// mergeTheirs merges the pull request of the other repository.
func (p *pairFixture) mergeTheirs() {
	p.t.Helper()
	p.mergePull(p.other, p.theirClone, theirHead)
}

// recordTheirs runs the merged command for the other repository.
func (p *pairFixture) recordTheirs() string {
	p.t.Helper()

	return p.cmd("merged", ref, "--repo", otherName)
}

// repoLines returns the REPO line of a landing that proposes the task in
// the other repository, as [prefixed] returns it.
func (p *pairFixture) repoLines(url string) []string {
	return []string{otherName + " " + pullLine(theirHead, p.theirClone, url)}
}

// ownResult returns the result of a landing that proposes the task in the
// repository of the run.
func (p *pairFixture) ownResult(url string) string {
	p.t.Helper()

	return "PR " + pullLine(prHead, p.clone(), url)
}

// pullLine returns how a landing names one pull request.
func pullLine(head, clone, url string) string {
	line := "head=" + head + " base=main path=" + clone
	if url != "" {
		line += " pr=" + url
	}

	return line
}

// lostReason returns the reason of the sync that a landing gives when the
// worktree and the branch of the task do not exist.
func lostReason(worktree string) string {
	return "The landing found neither the worktree " + worktree + " nor the branch " + taskHead + " of the task. Make" +
		" the change of the task in that worktree again."
}

// failsWith lands the task, which must fail with a result.
func (f *fixture) failsWith(code string) *landed {
	f.t.Helper()

	l := f.land()
	require.Equal(f.t, failedStatus, l.status, l.stdout+l.stderr)
	require.Equal(f.t, code, l.result(), l.stdout)

	return l
}

func TestRunHoldsOtherRepository(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	other := f.initOther("--repo-check", otherName+"=make")
	assert.Equal(
		t,
		map[string]*otherRepo{otherName: {Path: other, Base: "main", Check: "make"}},
		f.state().Config.Repos,
	)
	assert.Equal(t, []string{other + ", base main, check make"}, f.status("repo "+otherName))
	assert.Empty(t, f.status("repos"))

	// Another --repo flag keeps the check, and an empty command removes it.
	f.cmd("config", "--repo", otherBase)
	assert.Equal(t, "make", f.state().Config.Repos[otherName].Check)
	f.cmd("config", "--repo-check", otherName+"=")
	assert.Equal(t, []string{other + ", base main, check none"}, f.status("repo "+otherName))

	assert.Contains(t, f.refused("config", "--repo-check", "y=make"),
		"the run holds no repository y, so --repo-check cannot set its check")
	assert.NotContains(t, f.state().Config.Repos, "y")
}

func TestBranchTargetTakesNoOtherRepository(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.otherRepo()

	message := f.refused("init", "--run", f.run, "--repo", otherBase)
	assert.Contains(t, message, "takes no other repository")
	assert.Contains(t, message, "the target pr or pr:BRANCH")
	assert.False(t, has(f.run, stateFile))

	f.init()
	assert.Equal(t, []string{"none"}, f.status("repos"))

	message = f.refused("triage", f.rows(inOther()))
	assert.Contains(t, message, "the run holds no repository "+otherName)
	assert.Contains(t, message, "takes no other repository")
}

func TestRepoFlagRefusesWhatIsNoOtherRepository(t *testing.T) {
	t.Parallel()

	f := newGitFixture(t)
	other := f.initOther()
	repos := filepath.Dir(other)

	require.NoError(t, os.Mkdir(filepath.Join(repos, "plain"), 0o755))
	require.NoError(t, os.Symlink(f.repo, filepath.Join(repos, "own")))
	f.git(other, "worktree", "add", "-q", "-b", "side", filepath.Join(repos, "linked"))

	tests := map[string]struct {
		flag string
		want string

		// unset leaves out the variable that names the repos directory.
		unset bool
	}{
		"no repos directory":      {flag: otherBase, unset: true, want: reposDir + " names no repos directory"},
		"a missing directory":     {flag: "y=main", want: "holds no directory y"},
		"a directory without git": {flag: "plain=main", want: "is not a git repository:\nfatal: not a git"},
		"a missing base branch":   {flag: otherName + "=dev", want: "has no branch dev"},
		"a linked worktree": {
			flag: "linked=main", want: "is not the main checkout of its repository, which is " + other,
		},
		"the repository of the run": {flag: "own=main", want: "holds the repository of the run"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := f.forTest(t)
			if tc.unset {
				f.env = maps.Clone(f.env)
				f.env[reposDir] = ""
			}

			assert.Contains(t, f.refused("config", "--repo", tc.flag), tc.want)
		})
	}
}

func TestFlagsRefuseMalformedRepositoryValues(t *testing.T) {
	t.Parallel()

	const (
		name  = "give the name of a directory in the repos directory"
		state = "give STATE or NAME=STATE"
	)

	f := newFixture(t)
	f.initOther()

	tests := map[string]struct {
		want string
		args []string
	}{
		"a repository without a base": {
			args: []string{"config", "--repo", otherName}, want: "give NAME=BASE, such as x=main",
		},
		"an empty base": {
			args: []string{"config", "--repo", otherName + "= "}, want: "give NAME=BASE, such as x=main",
		},
		"a path as the repository": {args: []string{"config", "--repo", "../x=main"}, want: name},
		"a check without a command": {
			args: []string{"config", "--repo-check", otherName}, want: "give NAME=CMD, such as x='make check'",
		},
		"a check without a name":  {args: []string{"config", "--repo-check", "=make"}, want: name},
		"a hidden directory":      {args: []string{"config", "--no-repo", ".x"}, want: name},
		"a path in opened":        {args: []string{"opened", ref, pullURL, "--repo", "x/y"}, want: name},
		"an underscore in merged": {args: []string{"merged", ref, "--repo", "_x"}, want: name},
		"an unknown state":        {args: []string{"leftover", ref, "--pr", otherName + "=bogus"}, want: state},
		"a state without a name":  {args: []string{"leftover", ref, "--pr", "=merged"}, want: name},
		"a state of a path":       {args: []string{"leftover", ref, "--pr", "../x=merged"}, want: name},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := f.forTest(t)
			before := f.state()

			assert.Contains(t, f.refused(tc.args...), tc.want)
			assert.Equal(t, before, f.state())
		})
	}
}

func TestConfigKeepsRepositoryOfUnfinishedTask(t *testing.T) {
	t.Parallel()

	p := newPair(t, false, false)
	p.git(p.other, "branch", "dev")

	held := func() *otherRepo { return p.state().Config.Repos[otherName] }

	assert.Contains(t, p.refused("config", "--no-repo", otherName),
		"the tasks "+ref+" change the repository "+otherName)
	assert.Contains(t, p.refused("config", "--no-repo", "y"), "the run holds no repository y. It holds "+otherName)
	assert.Contains(t, p.refused("config", "--repo", otherName+"=dev"),
		"the tasks "+ref+" start from the base branch main of "+otherName+", so the run keeps that base branch")
	assert.Equal(t, "main", held().Base)

	p.set(ref, stateClosed)
	p.cmd("config", "--repo", otherName+"=dev")
	assert.Equal(t, "dev", held().Base)
	p.cmd("config", "--no-repo", otherName)
	assert.Nil(t, held())
	assert.Contains(t, p.refused("config", "--no-repo", otherName),
		"the run holds no repository "+otherName+". It holds none")
}

func TestConfigNamesBothPathsOfMovedRepository(t *testing.T) {
	t.Parallel()

	f := newGitFixture(t)
	before := f.initOther()
	f.triage(inOther())
	f.next()

	after := filepath.Join(f.tmp, "moved", otherName)
	require.NoError(t, os.MkdirAll(filepath.Dir(after), 0o755))
	require.NoError(t, os.Rename(before, after))
	require.NoError(t, os.Symlink(after, before))

	state := f.state()
	message := f.refused("config", "--repo", otherBase)
	assert.Contains(t, message, "the run holds the repository "+otherName+" of the tasks "+ref+" at "+before+
		", but the --repo flag finds it at "+after+". Restore the main checkout of "+otherName+" at "+before+". ")
	assert.NotContains(t, message, "base branch")
	assert.Equal(t, state, f.state())

	f.set(ref, stateClosed)
	f.cmd("config", "--repo", otherBase)
	assert.Equal(t, after, f.state().Config.Repos[otherName].Path)
}

func TestOtherRepoChangeRefusal(t *testing.T) {
	t.Parallel()

	const (
		wantBase = "the tasks " + ref + " start from the base branch main of x, so the run keeps that base branch"
		wantPath = "the run holds the repository x of the tasks " + ref + " at /x, but the --repo flag finds it at" +
			" /new/x. Restore the main checkout of x at /x. " + restoreHelp
	)

	tests := map[string]struct {
		path  string
		base  string
		tasks string
		want  string
	}{
		"the same values":     {path: "/x", base: "main", tasks: ref},
		"another base branch": {path: "/x", base: "dev", tasks: ref, want: wantBase},
		"another path":        {path: "/new/x", base: "main", tasks: ref, want: wantPath},
		"another path and another base branch": {
			path:  "/new/x",
			base:  "dev",
			tasks: ref,
			want:  wantBase + ", and " + wantPath,
		},
		"other values without a task": {path: "/new/x", base: "dev"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			held := &otherRepo{Path: "/x", Base: "main"}
			assert.Equal(t, tc.want, held.changeRefusal("x", tc.path, tc.base, tc.tasks))
		})
	}
}

func TestRepoFlagComparesBaseBranchWithItsUpstreamBranch(t *testing.T) {
	t.Parallel()

	f := newGitFixture(t)
	other := f.initOther()

	args := []string{"config", "--repo", otherBase}
	assert.Contains(t, f.call(args...).stderr, "config did not compare main of "+other+
		" with a remote branch, because main follows no remote branch")

	f.git(other, "remote", "add", "origin", filepath.Join(f.tmp, "remote"))
	f.git(other, "update-ref", remoteRefs+"origin/main", "main")
	f.git(other, "branch", "-q", "--set-upstream-to", "origin/main", "main")
	assert.NotContains(t, f.call(args...).stderr, "did not compare")

	f.git(other, "commit", "-q", "--allow-empty", "-m", "local")

	before := f.state()
	message := f.refused(args...)
	assert.Contains(t, message, "each task of the repository "+other+" starts from the local branch main, which holds"+
		" 1 commit that its upstream branch origin/main lacks")
	assert.Contains(t, message, " local\n")
	assert.Equal(t, before, f.state())
}

func TestTriageRefusesRowThatDropsRepositoryOfBranch(t *testing.T) {
	t.Parallel()

	p := newPair(t, false, false)
	before := p.task(ref)

	assert.Contains(t, p.refused("triage", p.rows(row(ref))),
		ref+": the task has the branch "+taskHead+" in "+p.other+", so the row keeps the repository "+otherName)
	assert.Equal(t, before, p.task(ref))
}

func TestTriageRefusesReposField(t *testing.T) {
	t.Parallel()

	const form = ": the repos field maps the name of each other repository to a list of files"

	f := newFixture(t)
	f.initOther()

	tests := map[string]struct {
		repos any
		want  string
	}{
		"a list":                {repos: []string{otherName}, want: form},
		"a text for the files":  {repos: map[string]string{otherName: theirFile}, want: form},
		"a number for a file":   {repos: map[string][]int{otherName: {1}}, want: form},
		"no list for the files": {repos: map[string][]string{otherName: nil}, want: form},
		"null for a file":       {repos: map[string][]any{otherName: {nil}}, want: form},
		"an unknown repository": {repos: map[string][]string{"y": {}}, want: ": the run holds no repository y"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := f.forTest(t)
			file := f.encode([]any{map[string]any{"ref": ref, "title": "t", "files": []string{}, "repos": tc.repos}},
				t.TempDir(), "rows.json")

			assert.Contains(t, f.refused("triage", file), ref+tc.want)
			assert.Empty(t, f.state().Tasks)
		})
	}
}

func TestWatchMeasuresFileSystemOfWorkClones(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	other := f.initOther()
	disks := func() []string { return prefixed(f.cmd("status"), "disk ") }

	// A command that measures the main checkout names a path that it cannot
	// measure.
	require.NoError(t, os.Rename(other, filepath.Join(f.tmp, "moved")))
	assert.NotContains(t, strings.Join(disks(), "\n"), other+":")

	for _, path := range f.state().Config.DiskPaths {
		f.cmd("config", "--no-disk-path", path)
	}

	found := disks()
	require.Len(t, found, 1)
	assert.True(t, strings.HasPrefix(found[0], filepath.Join(f.tmp, "runs")+": "), found[0])
}

func TestNextStartsTasksThatEditSameFile(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// rows holds the fields of the tasks ref and otherRef.
		rows [2]map[string]any
		want []string
	}{
		"in the repository of the run": {
			rows: [2]map[string]any{{"files": []string{changedFile}}, {"files": []string{changedFile}}},
			want: []string{otherRef, ref},
		},
		"in the other repository": {
			rows: [2]map[string]any{inOther(theirFile), inOther(theirFile)},
			want: []string{otherRef, ref},
		},
		"a task that comes after the other task": {
			rows: [2]map[string]any{
				{"files": []string{changedFile}, "after": []string{otherRef}}, {"files": []string{changedFile}},
			},
			want: []string{otherRef},
		},
		"a task marked last": {
			rows: [2]map[string]any{
				{"files": []string{changedFile}}, {"files": []string{changedFile}, "last": true},
			},
			want: []string{ref},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.initOther()

			tc.rows[0]["ref"], tc.rows[1]["ref"] = ref, otherRef
			f.triage(tc.rows[0], tc.rows[1])
			assert.Equal(t, tc.want, f.next())
		})
	}
}

func TestTriageRecordsFilesRelativeToTheirRepository(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	other := f.initOther()
	f.triage(inOther(filepath.Join(other, theirFile)))
	assert.Equal(t, []string{theirFile}, f.task(ref).Repos[otherName].Files)
}

func TestNextGivesTaskWorktreeInEachRepository(t *testing.T) {
	t.Parallel()

	p := newPair(t, false, false)
	wt := filepath.Join(p.workOf(otherName), "t-"+ref)

	assert.Equal(t, launchRepo{
		Name: otherName, Repo: p.other, Base: "main", Worktree: wt, Branch: taskHead,
		Message: filepath.Join(p.taskDir(ref), "msg-"+otherName+".txt"),
	}, p.theirs)
	assert.Equal(t, taskHead, p.git(wt, "branch", "--show-current"))
	assert.Contains(t, p.branches(p.theirClone), taskHead)

	// The main checkouts know nothing of the task.
	for _, checkout := range []string{p.repo, p.other} {
		assert.Empty(t, p.git(checkout, "status", "--porcelain"))
		assert.Equal(t, []string{"main"}, p.branches(checkout))
		assert.Equal(t, []string{checkout}, prefixed(p.git(checkout, "worktree", "list", "--porcelain"), "worktree "))
	}
}

func TestArgsResumesTaskWithCommitOnlyInOtherRepository(t *testing.T) {
	t.Parallel()

	resumed := newPair(t, false, true)
	launch := resumed.one(resumed.cmd("args", ref))
	require.NotNil(t, launch.Task.Resume)
	assert.Equal(t, 1, launch.Task.Resume.Round)
}

func TestLandingProposesTaskInEachRepository(t *testing.T) {
	t.Parallel()

	p := newPair(t, true, true)
	out := p.land()

	require.Zero(t, out.status, out.stdout+out.stderr)
	assert.Equal(t, p.repoLines(""), prefixed(out.stdout, "REPO "))
	assert.Contains(t, out.action(), "REPO line")
	assert.Equal(t, p.ownResult(""), out.result())
	assert.Len(t, out.lines, 3)
	assert.Contains(t, p.branches(p.theirClone), theirHead)
	assert.Contains(t, p.branches(p.clone()), prHead)
	assert.False(t, has(p.own.Worktree))
	assert.False(t, has(p.theirs.Worktree))

	assert.Equal(t, stateProposed, p.task(ref).State)
	assert.Equal(t, theirHead, p.task(ref).Repos[otherName].Branch)
	assert.Equal(t, []string{
		ref + " waits for the push of " + prHead + " and its pull request | t",
		ref + " in " + otherName + " waits for the push of " + theirHead + " and its pull request | t",
	}, prefixed(p.cmd("status"), "proposed "))

	// The commands of the pull requests take only a repository of the task.
	before := p.task(ref)

	for _, command := range [][]string{{"opened", ref, pullURL}, {"merged", ref}} {
		assert.Contains(t, p.refused(append(command, "--repo", "y")...), ref+" does not change the repository y. The"+
			" other repositories of "+ref+" are "+otherName)
	}

	assert.Equal(t, before, p.task(ref))
}

func TestLandingProposesOnlyRepositoryWithChange(t *testing.T) {
	t.Parallel()

	p := newPair(t, false, true)
	out := p.land()

	require.Zero(t, out.status, out.stdout+out.stderr)
	assert.Equal(t, p.repoLines(""), prefixed(out.stdout, "REPO "))
	assert.Equal(t, codePR, out.result())
	assert.Contains(t, out.action(), "holds no change in "+p.repo)

	// The worktree and the branch remain there until the task lands.
	assert.True(t, has(p.own.Worktree))
	assert.Empty(t, p.task(ref).Branch)
}

func TestLandingFailsInOtherRepository(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		setup  func(p *pairFixture)
		action func(p *pairFixture) string
		want   string
		flags  []string
	}{
		"a failed check": {
			flags:  []string{"--repo-check", otherName + "=exit 1"},
			setup:  func(*pairFixture) {},
			want:   codeCheckFail,
			action: func(*pairFixture) string { return ref + "." + otherName + ".check.log" },
		},
		"no message": {
			setup:  func(p *pairFixture) { require.NoError(p.t, os.Remove(p.theirs.Message)) },
			want:   codeNoMessage,
			action: func(p *pairFixture) string { return p.theirs.Message + " does not exist or holds no text." },
		},
		"a conflict": {
			setup:  func(p *pairFixture) { p.commitFile(p.other, theirFile, "conflict\n", "c") },
			want:   codeConflict,
			action: func(*pairFixture) string { return "The base branch main moved" },
		},
		"a blocked branch name": {
			// git does not keep a branch below the name of another branch.
			setup:  func(p *pairFixture) { p.git(p.theirClone, "branch", "fix") },
			want:   codeBranchTaken,
			action: func(*pairFixture) string { return "rename or delete the branch fix," },
		},
		"a task ref in the diff": {
			setup: func(p *pairFixture) { p.commitFile(p.theirs.Worktree, theirFile, ref+"\n", "wip") },
			want:  codeRefInDiff,
			action: func(p *pairFixture) string {
				return "Remove each task ref from the lines that the change adds in " + p.theirs.Worktree + ","
			},
		},
		"a task ref in a commit message": {
			setup: func(p *pairFixture) { p.commitFile(p.theirs.Worktree, theirFile, "b\n", "wip "+ref) },
			want:  codeLogHasRef,
			action: func(p *pairFixture) string {
				return "cd " + proc.Quote(p.theirs.Worktree) + " && git reset --soft"
			},
		},
		"a dirty worktree": {
			setup: func(p *pairFixture) { p.write("probe\n", p.theirs.Worktree, "probe") },
			want:  codeWorktreeDirty,
			action: func(p *pairFixture) string {
				return "The worktree " + p.theirs.Worktree + " holds changes"
			},
		},
		"a missing worktree": {
			setup: func(p *pairFixture) {
				p.git(p.theirClone, "worktree", "remove", "--force", p.theirs.Worktree)
			},
			want: codeNoWorktree,
			action: func(p *pairFixture) string {
				return "Then run " + proc.Join("git", "worktree", "add", p.theirs.Worktree, taskHead)
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newPair(t, true, true, tc.flags...)
			tc.setup(p)

			before := p.git(p.other, "rev-parse", "HEAD")
			action := p.failsWith(tc.want).action()

			assert.True(
				t,
				strings.HasPrefix(action, "The landing failed in the repository "+otherName+", in the worktree "+
					p.theirs.Worktree+" of the clone "+p.theirClone+", on the branch "+taskHead+". "),
				action,
			)
			assert.Contains(t, action, tc.action(p))
			assert.NotContains(t, action, "set "+ref)
			assert.Equal(t, stateApproved, p.task(ref).State)
			assert.Empty(t, p.task(ref).Repos[otherName].Branch)
			assert.Equal(t, before, p.git(p.other, "rev-parse", "HEAD"))

			if tc.want != codeNoWorktree {
				// A failed merge leaves the worktree as it was.
				assert.NotContains(t, p.git(p.theirs.Worktree, "status", "--porcelain"), "UU")
			}
		})
	}
}

func TestLandingWithoutWorktreeOrBranchGivesSync(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// own says whether the task commits in the repository of the run.
		own bool

		// theirs says whether the test deletes the work of the other
		// repository.
		theirs bool
		sync   bool
	}{
		"the other repository":      {own: true, theirs: true, sync: true},
		"the repository of the run": {own: true, sync: true},
		"no commit elsewhere":       {theirs: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newPair(t, tc.own, true)

			wt, clone := p.own.Worktree, p.clone()
			if tc.theirs {
				wt, clone = p.theirs.Worktree, p.theirClone
			}

			p.git(clone, "worktree", "remove", "--force", wt)
			p.git(clone, "branch", "-q", "-D", taskHead)

			action := p.failsWith(codeNoWorktree).action()
			assert.Contains(t, action, lostWorktree(clone)+" The branch "+taskHead+" is gone as well,")

			if !tc.sync {
				assert.Contains(t, action, "The relaunch starts from main at the implementer.")
				assert.Nil(t, p.one(p.cmd("args", ref)).Task.Resume)

				return
			}

			reason := lostReason(wt)
			assert.Contains(
				t,
				action,
				" so the change of the task there is lost. Another repository of the task holds a"+
					" commit of the task, so a plain relaunch resumes at a review round. Sync the task with aven-ultra close"+
					" args "+ref+" --sync "+proc.Quote(reason)+" The relaunch cuts a new branch "+taskHead+" from main there."+
					" Land the task after its launch ends approved or landable.",
			)
			assert.NotContains(t, action, "at the implementer")

			relaunch := p.one(p.cmd("args", ref, "--sync", reason))
			require.NotNil(t, relaunch.Task.Resume)
			assert.Equal(t, reason, relaunch.Task.Resume.Sync)
			assert.True(t, has(wt))
			assert.Equal(t, "0", p.git(clone, "rev-list", "--count", "main.."+taskHead))
		})
	}
}

// emptyPair is the start of the action of a task whose branches hold no
// change of their own.
const emptyPair = "The branches of the task hold no change of their own. Read the summary and the notes of the last" +
	" result of the task. When they say that the task does not need a change, close the task: " + closeCommand + "."

// resetSteps returns the part of the action that resets worktrees.
func resetSteps(worktrees ...string) string {
	if len(worktrees) == 0 {
		return " Otherwise relaunch the task with aven-ultra close args " + ref + "."
	}

	steps := make([]string, 0, len(worktrees))
	for _, wt := range worktrees {
		steps = append(steps, proc.Join("git", "-C", wt, "reset", "-q", "--hard", "main"))
	}

	return " Otherwise run " + strings.Join(steps, " and ") + ", and relaunch the task with aven-ultra close args " +
		ref + "."
}

// assertRestarts resets worktrees as the action of an empty task says, and
// it checks that the relaunch then starts at the implementer.
func (p *pairFixture) assertRestarts(worktrees ...string) {
	p.t.Helper()

	for _, wt := range worktrees {
		p.git(wt, "reset", "-q", "--hard", "main")
	}

	assert.Nil(p.t, p.one(p.cmd("args", ref)).Task.Resume)
}

// commitCancelled commits a file and then its removal.
func (p *pairFixture) commitCancelled(worktree string) {
	p.t.Helper()
	p.commitFile(worktree, "z.txt", "z\n", "add")
	p.commitRemoval(worktree, "z.txt")
}

func TestEmptyActionResetsEachBranchThatHoldsCommits(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// worktrees returns the worktrees whose branches get commits that
		// cancel each other out.
		worktrees func(p *pairFixture) []string
	}{
		"no commit": {worktrees: func(*pairFixture) []string { return nil }},
		"commits in the other repository": {
			worktrees: func(p *pairFixture) []string { return []string{p.theirs.Worktree} },
		},
		"commits in both repositories": {
			worktrees: func(p *pairFixture) []string { return []string{p.own.Worktree, p.theirs.Worktree} },
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newPair(t, false, false)
			worktrees := tc.worktrees(p)

			for _, wt := range worktrees {
				p.commitCancelled(wt)
			}

			assert.Equal(t, emptyPair+resetSteps(worktrees...)+dontSync, p.failsWith(codeEmpty).action())
			p.assertRestarts(worktrees...)
		})
	}
}

func TestEmptyActionOfProposedTaskClosesPullRequest(t *testing.T) {
	t.Parallel()

	// The first landing proposes the task only in the repository of the run,
	// and the relaunch reverts the change there.
	p := newRelaunchedPair(t, true, false, "")
	p.commitRemoval(p.own.Worktree, changedFile)
	p.commitCancelled(p.theirs.Worktree)

	assert.Equal(t, emptyPair+" Close the pull request "+pullURL+" first when it is open."+
		resetSteps(p.own.Worktree, p.theirs.Worktree)+" The remote holds the branch of that pull request, so set"+
		" force_with_lease on the next push."+dontSync, p.failsWith(codeEmpty).action())
	p.assertRestarts(p.own.Worktree, p.theirs.Worktree)
}

// madeThere returns the part of the action that finds the commit that made
// the change of the task in a main checkout.
func madeThere(checkout string) string {
	return "A commit of main in the main checkout " + checkout + " made the change of the task there. Find that commit," +
		" such as with " + proc.Join(
		"git",
		"-C",
		checkout,
		"log",
		"--oneline",
		"main",
	) + " -- <file> for a file of the" +
		" task there."
}

func TestEmptyActionNamesRepositoryWhoseBaseBranchMadeChange(t *testing.T) {
	t.Parallel()

	const (
		landed = " comes from this task, the task has landed, so run " + landedCommand + "." + otherCommit
	)

	tests := map[string]struct {
		setup func(t *testing.T) *pairFixture
		want  func(p *pairFixture) string
	}{
		"the other repository": {
			setup: func(t *testing.T) *pairFixture {
				t.Helper()

				return newPair(t, false, true)
			},
			want: func(p *pairFixture) string { return madeThere(p.other) + " When the commit" + landed },
		},
		"both repositories": {
			setup: func(t *testing.T) *pairFixture {
				t.Helper()

				p := newPair(t, true, true)
				p.commitFile(p.repo, changedFile, "a\n", "same")

				return p
			},
			want: func(p *pairFixture) string {
				return madeThere(p.repo) + " " + madeThere(p.other) + " When each commit" + landed
			},
		},
		// The merge of the pull request of the repository of the run did not
		// make the change of the other repository. So the action closes that
		// pull request, and it does not name the merge.
		"the other repository after a revert of the proposed change": {
			setup: func(t *testing.T) *pairFixture {
				t.Helper()

				p := newRelaunchedPair(t, true, false, "")
				p.commitRemoval(p.own.Worktree, changedFile)
				p.commitTheirs()

				return p
			},
			want: func(p *pairFixture) string {
				return madeThere(p.other) + " When the commit" + landed + " Close the pull request " + pullURL +
					" first when it is open."
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := tc.setup(t)
			p.commitFile(p.other, theirFile, "a\n", "same")
			assert.Equal(t, tc.want(p)+dontSync, p.failsWith(codeEmpty).action())
		})
	}
}

func TestRelaunchNamesEachRecordedPullRequest(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		url    string
		want   string
		opened []string
	}{
		"both": {
			opened: []string{otherName, ""},
			url:    pullURL,
			want: "The task records the pull requests " + theirURL + " and " + pullURL + ". Read the state of each of them" +
				" before you push its branch, and act on that state.",
		},
		"only that of the other repository": {
			opened: []string{otherName},
			want: "The task records the pull request " + theirURL + ". Read its state before you push its branch, and act" +
				" on that state.",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newRelaunchedPair(t, true, true, tc.opened...)
			out := p.land()

			require.Zero(t, out.status, out.stdout+out.stderr)
			assert.Equal(t, p.repoLines(theirURL), prefixed(out.stdout, "REPO "))
			assert.Contains(t, out.action(), tc.want)
			assert.Equal(t, p.ownResult(tc.url), out.result())
		})
	}
}

func TestLandingAfterOtherPullRequestMerged(t *testing.T) {
	t.Parallel()

	const read = "Read the state of the pull request " + theirURL + " of the task there"

	revert := func(p *pairFixture) { p.commitRemoval(p.theirs.Worktree, theirFile) }

	tests := map[string]struct {
		change func(p *pairFixture)
		want   string
		opened []string
	}{
		"merged":   {change: (*pairFixture).mergeTheirs, opened: []string{otherName, ""}, want: read},
		"reverted": {change: revert, opened: []string{otherName, ""}, want: read},
		// The change no longer touches the repository, so the fixer removed
		// its message.
		"reverted without message": {
			change: func(p *pairFixture) {
				revert(p)
				require.NoError(p.t, os.Remove(p.theirs.Message))
			},
			opened: []string{otherName, ""},
			want:   read,
		},
		"merged without record": {
			change: (*pairFixture).mergeTheirs,
			opened: []string{""},
			want: "The task records no pull request there. When the remote holds an open pull request of " + theirHead +
				", close it.",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newRelaunchedPair(t, true, true, tc.opened...)
			tc.change(p)

			// The repository of the run still holds a change of the task.
			action := p.failsWith(codeEmpty).action()
			assert.Contains(t, action, "An earlier landing proposed the task in "+otherName)
			assert.Contains(t, action, tc.want)
			assert.Contains(t, action, "aven-ultra close merged "+ref+" --repo "+otherName)
			assert.NotContains(t, action, "set "+ref)
			assert.Equal(t, stateApproved, p.task(ref).State)

			out := p.recordTheirs()
			assert.True(t, strings.HasPrefix(out, ref+" merged in "+otherName+"\n"), out)
			assert.Contains(t, out, ref+" stays approved.")
			assert.Contains(t, out, "land "+ref+" --next")
			assert.False(t, has(p.theirs.Worktree))
			assert.NotContains(t, p.branches(p.theirClone), theirHead)
			assert.Equal(t, stateApproved, p.task(ref).State)
			assert.NotEmpty(t, p.task(ref).Repos[otherName].Merged)

			// The next landing proposes the rest of the task.
			rest := p.land()
			require.Zero(t, rest.status, rest.stdout+rest.stderr)
			assert.Equal(t, p.ownResult(pullURL), rest.result())
			assert.Empty(t, prefixed(rest.stdout, "REPO "))
		})
	}
}

func TestMergedChangesNothingOfApprovedTaskWhenRefused(t *testing.T) {
	t.Parallel()

	p := newRelaunchedPair(t, true, true, otherName, "")
	p.mergeTheirs()
	p.failsWith(codeEmpty)

	wt, before := p.theirs.Worktree, p.task(ref)
	refused := func(want string) {
		t.Helper()
		assert.Contains(t, p.refused("merged", ref, "--repo", otherName), want)
		assert.Equal(t, before, p.task(ref))
		assert.True(t, has(wt))
		assert.Contains(t, p.branches(p.theirClone), theirHead)
	}

	probe := p.write("probe\n", wt, "probe")

	refused("the worktree " + wt + " of " + ref + " holds changes")
	require.NoError(t, os.Remove(probe))

	p.git(p.theirClone, "worktree", "lock", wt)
	refused("git cannot remove the worktree " + wt + ", so the command changed nothing")
	p.git(p.theirClone, "worktree", "unlock", wt)

	// A landing reads the worktrees of an approved task.
	unlock := p.holdLandings()

	refused(ref + " is approved, and a landing holds the landing lock of the run")
	unlock()

	assert.Contains(t, p.recordTheirs(), ref+" stays approved.")
	assert.False(t, has(wt))
}

func TestMergedTakesProposedTaskWhileLandingRuns(t *testing.T) {
	t.Parallel()

	p := newPair(t, true, true)
	require.Zero(t, p.land().status)
	p.mergeTheirs()

	defer p.holdLandings()()

	assert.True(t, strings.HasPrefix(p.recordTheirs(), ref+" merged in "+otherName+"\n"))
}

func TestMergedRefusesTaskThatRuns(t *testing.T) {
	t.Parallel()

	p := newRelaunchedPair(t, true, true, otherName, "")
	assert.Contains(t, p.refused("merged", ref, "--repo", otherName),
		ref+" is inflight, and the merged command takes only a proposed task or an approved task")

	// Without --repo, the command takes only a proposed task.
	p.set(ref, stateApproved)
	assert.Contains(t, p.refused("merged", ref),
		ref+" is approved, and the merged command takes only a proposed task.")
	assert.Equal(t, stateApproved, p.task(ref).State)
}

func TestLandingWithoutOwnChangeAfterOtherPullRequestMerged(t *testing.T) {
	t.Parallel()

	p := newRelaunchedPair(t, false, true, otherName)
	p.mergeTheirs()
	p.failsWith(codeEmpty)
	p.recordTheirs()

	action := p.failsWith(codeEmpty).action()
	assert.Contains(t, action, "its pull request in "+otherName+" merged")
	assert.Contains(t, action, "Run "+landedCommand)
	assert.NotContains(t, action, stateClosed)

	p.set(ref, stateLanded)
	assert.Equal(t, stateLanded, p.task(ref).State)
	assert.False(t, has(p.own.Worktree))
	assert.False(t, has(p.theirs.Worktree))
}

func TestLandingProposesOtherRepositoryAfterOwnChangeWent(t *testing.T) {
	t.Parallel()

	revert := func(p *pairFixture) { p.commitRemoval(p.own.Worktree, changedFile) }

	tests := map[string]struct {
		change func(p *pairFixture)
	}{
		"merged":   {change: func(p *pairFixture) { p.mergePull(p.repo, p.clone(), prHead) }},
		"reverted": {change: revert},
		"reverted without message": {change: func(p *pairFixture) {
			revert(p)
			require.NoError(p.t, os.Remove(filepath.Join(p.own.Dir, "msg.txt")))
		}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newRelaunchedPair(t, true, true, otherName, "")
			tc.change(p)
			p.commitFile(p.theirs.Worktree, "c.txt", "c\n", "more")

			out := p.land()
			require.Zero(t, out.status, out.stdout+out.stderr)
			assert.Equal(t, codePR, out.result())
			assert.Equal(t, p.repoLines(theirURL), prefixed(out.stdout, "REPO "))

			// The other repository still holds a change, so the action neither
			// lands nor closes the task.
			action := out.action()
			assert.Contains(t, action, "An earlier landing proposed the task in "+p.repo+" on the branch "+prHead+
				", which now holds no change against main.")
			assert.Contains(t, action, "Read the state of "+pullURL+" with mcp__github__pull_request_read")
			assert.Contains(t, action, "run aven-ultra close merged "+ref+", which lands the task")
			assert.NotContains(t, action, "set "+ref)

			held := p.task(ref)
			assert.Equal(t, []string{stateProposed, prHead, pullURL}, []string{held.State, held.Branch, held.PR})
			assert.False(t, has(p.own.Worktree))
			assert.Contains(t, p.branches(p.clone()), prHead)

			// A new session finds the steps of the action in the status.
			after := "and push nothing to " + prHead + ". After the other pull requests merge, run merged " + ref +
				", which lands the task | t"
			assert.Contains(t, prefixed(p.cmd("status"), "proposed "),
				ref+" holds no change on "+prHead+". Close its pull request "+pullURL+" when it is open, "+after)

			p.mergeTheirs()

			merged := p.recordTheirs()
			assert.Contains(t, merged, "main holds the change of the branch "+prHead+" of "+ref+" in "+p.repo+".")
			assert.Contains(t, merged, "Otherwise run aven-ultra close merged "+ref+", which lands the task")
			assert.Equal(t, mergedTask, p.cmd("merged", ref))
			assert.Equal(t, stateLanded, p.task(ref).State)
			assert.NotContains(t, p.branches(p.clone()), prHead)
		})
	}
}

func TestLandingNamesBranchOfDroppedRepositoryWithoutPullRequest(t *testing.T) {
	t.Parallel()

	p := newRelaunchedPair(t, true, true, otherName)
	p.commitRemoval(p.own.Worktree, changedFile)

	out := p.land()
	require.Zero(t, out.status, out.stdout+out.stderr)
	assert.Equal(t, codePR, out.result())
	assert.Equal(t, p.repoLines(theirURL), prefixed(out.stdout, "REPO "))
	assert.Contains(t, out.action(), "So a pull request of "+prHead+" merged, or the task no longer changes "+p.repo+
		". The task records no pull request there. When the remote holds an open pull request of "+prHead+", close it."+
		" After the pull requests of the REPO lines merge")
	assert.NotContains(t, out.action(), readPull)
	assert.Contains(t, prefixed(p.cmd("status"), "proposed "), ref+" holds no change on "+prHead+". Close an open pull"+
		" request of "+prHead+", and push nothing to "+prHead+". After the other pull requests merge, run merged "+ref+
		", which lands the task | t")
}

func TestQueuedLandingKeepsCheckOfOtherRepository(t *testing.T) {
	t.Parallel()

	p := newPair(t, true, true)
	unlock := p.holdLandings()

	defer unlock()

	landing := p.start("land", ref)

	p.waitFor("the landing did not set the task to approved", func() bool {
		return p.task(ref).State == stateApproved
	})
	p.cmd("config", "--repo-check", otherName+"=exit 1")
	unlock()

	out := p.newLanded(landing.wait())
	require.Zero(t, out.status, out.stdout+out.stderr)
	assert.Equal(t, p.ownResult(""), out.result())
}

func TestLandingThatWaitsForLockReadsMergeOfOtherRepository(t *testing.T) {
	t.Parallel()

	p := newRelaunchedPair(t, true, true, otherName, "")
	p.mergeTheirs()

	unlock := p.holdLandings()
	landing := p.in("queued").start("land", ref)

	// A landing saves the state before it waits for the lock.
	p.waitFor("the landing did not start", func() bool { return p.state().Session == "queued" })

	// The merged command does this before the landing takes the lock.
	p.git(p.theirClone, "worktree", "remove", p.theirs.Worktree)
	p.git(p.theirClone, "branch", "-q", "-D", theirHead)
	p.edit(func(st *state) { st.Tasks[ref].Repos[otherName].Merged = p.git(p.other, "rev-parse", "main") })
	unlock()

	out := p.newLanded(landing.wait())
	require.Zero(t, out.status, out.stdout+out.stderr)
	assert.Equal(t, p.ownResult(pullURL), out.result())
	assert.Empty(t, prefixed(out.stdout, "REPO "))
}

func TestLandingProposesTaskWhoseWorktreeStaysInOtherRepository(t *testing.T) {
	t.Parallel()

	p := newPair(t, true, true)
	wt := p.theirs.Worktree
	command := proc.Join("git", "worktree", "remove", "--force", wt)

	p.git(p.theirClone, "worktree", "lock", wt)

	out := p.land()
	require.Equal(t, 1, out.status, out.stdout+out.stderr)

	reports := out.failures()
	require.Len(t, reports, 1)
	assert.Equal(t, command, reports[0].command)
	assert.Contains(t, reports[0].err, "locked")

	want := keptWorktree(wt, p.theirClone) + "Until the worktree goes, aven-ultra close merged " + ref + " --repo " +
		otherName + " fails, because the worktree has the branch " + theirHead + " checked out, and git deletes no such" +
		" branch. "
	assert.True(t, strings.HasPrefix(out.action(), want), out.action())
	assert.Equal(t, p.ownResult(""), out.result())
	assert.Equal(t, stateProposed, p.task(ref).State)
	p.git(p.theirClone, "worktree", "unlock", wt)
	p.mergeTheirs()

	// The worktree keeps the branch, so the command changes nothing.
	before := p.task(ref)

	assert.Contains(t, p.refused("merged", ref, "--repo", otherName),
		"Remove the worktree with "+command+" in the clone "+p.theirClone+",")
	assert.Equal(t, before, p.task(ref))
	assert.True(t, has(wt))

	p.git(p.theirClone, "worktree", "remove", "--force", wt)
	p.recordTheirs()
	assert.NotContains(t, p.branches(p.theirClone), theirHead)
}

// tripleFixture is a run whose task holds a change in the repository of the
// run and in two other repositories. Create one with [newTriple].
type tripleFixture struct {
	*fixture

	// others maps the name of each other repository to its main checkout.
	others map[string]string
}

// tripleHead returns the pull request branch of a [tripleFixture] in another
// repository.
func tripleHead(name string) string {
	return "fix/change-" + name
}

func newTriple(t *testing.T) *tripleFixture {
	t.Helper()

	f := newGitFixture(t)
	x := f.initOther()
	y := filepath.Join(filepath.Dir(x), "y")

	copyTemplate(t, y)
	f.cmd("config", "--repo", "y=main")
	f.triage(map[string]any{"ref": ref, "repos": map[string][]string{otherName: {"x.txt"}, "y": {"y.txt"}}})

	task := f.launches(f.cmd("next"))[0].Task
	f.commitFile(task.Worktree, changedFile, "a\n", "wip")
	f.write(subject+"\n", task.Dir, "msg.txt")

	for _, other := range task.Repos {
		f.commitFile(other.Worktree, other.Name+".txt", "a\n", "wip")
		f.write("fix: change "+other.Name+"\n", other.Message)
	}

	require.Zero(t, f.land().status)

	return &tripleFixture{fixture: f, others: map[string]string{otherName: x, "y": y}}
}

// merge merges the pull request of one other repository, and it returns the
// commit of the merge.
func (r *tripleFixture) merge(name string) string {
	r.t.Helper()
	r.mergePull(r.others[name], r.cloneOf(name), tripleHead(name))

	return r.git(r.others[name], "rev-parse", "main")
}

func TestMergedNamesPinsAfterLastOtherMerge(t *testing.T) {
	t.Parallel()

	r := newTriple(t)

	// The text about the pins waits for the last merge, so that one sync
	// moves every pin.
	first := r.merge(otherName)
	assert.Equal(t, ref+" merged in "+otherName+"\n"+ref+" waits for the merge of its pull requests in y\n",
		r.cmd("merged", ref, "--repo", otherName))

	second := r.merge("y")
	out := r.cmd("merged", ref, "--repo", "y")
	assert.Contains(t, out, "needs a pin to a commit of "+otherName+" or y,")

	for name, commit := range map[string]string{otherName: first, "y": second} {
		assert.Contains(t, out, "The branch main of "+name+" held the merge at "+commit+" when the run recorded it.")
	}
}

func TestMergedOfApprovedTaskNamesPinsAfterLastOtherMerge(t *testing.T) {
	t.Parallel()

	r := newTriple(t)
	r.cmd("args", ref, "--sync", "review")
	r.merge(otherName)
	r.failsWith(codeEmpty)

	assert.Equal(t, ref+" merged in "+otherName+"\n"+ref+" stays approved, and it waits for the merge of its pull"+
		" requests in y. Land the task again: aven-ultra close land "+ref+" --next\n",
		r.cmd("merged", ref, "--repo", otherName))

	// The next landing proposes the rest of the task.
	out := r.land()
	require.Zero(t, out.status, out.stdout+out.stderr)
	assert.Equal(t, []string{"y " + pullLine(tripleHead("y"), r.cloneOf("y"), "")}, prefixed(out.stdout, "REPO "))
	assert.Equal(t, "PR "+pullLine(prHead, r.clone(), ""), out.result())

	r.merge("y")

	merged := r.cmd("merged", ref, "--repo", "y")
	assert.Contains(t, merged, "args "+ref+" --sync")
	assert.Contains(t, merged, "needs a pin to a commit of "+otherName+" or y,")
}

func TestPullRequestOfRunMergesLast(t *testing.T) {
	t.Parallel()

	p := newPair(t, true, true)
	require.Zero(t, p.land().status)

	// The branch of the repository of the run still waits for its push.
	assert.Equal(t, ref+" proposed in "+otherName+" "+theirURL+"\nACTION Push the next branch of "+ref+" and open its"+
		" pull request, as "+p.reference("repositories.md")+" says. aven-ultra close status names the branch.\n",
		p.cmd("opened", ref, theirURL, "--repo", otherName))
	assert.Contains(t, prefixed(p.cmd("status"), "proposed "),
		ref+" in "+otherName+" waits for the merge of "+theirURL+" | t")

	p.mergePull(p.repo, p.clone(), prHead)
	assert.Contains(t, p.refused("merged", ref), "records no merge in "+otherName)
	assert.Contains(t, p.branches(p.clone()), prHead)

	p.mergeTheirs()

	out := p.recordTheirs()
	assert.True(t, strings.HasPrefix(out, ref+" merged in "+otherName+"\n"), out)
	assert.Contains(t, out, "args "+ref+" --sync")
	assert.NotContains(t, p.branches(p.theirClone), theirHead)
	assert.Equal(t, stateProposed, p.task(ref).State)
	assert.Contains(t, p.refused("merged", ref, "--repo", otherName), "merged already")

	assert.Equal(t, mergedTask, p.cmd("merged", ref))
	assert.Equal(t, stateLanded, p.task(ref).State)
	assert.Contains(t, p.edits(), ref+" done")
}

func TestMergeOfOtherRepositoryLandsTaskWithoutOwnChange(t *testing.T) {
	t.Parallel()

	p := newPair(t, false, true)
	require.Zero(t, p.land().status)
	assert.Contains(t, p.refused("merged", ref), "proposed no pull request in the repository "+p.repo)

	p.mergeTheirs()

	lines := strings.Split(p.recordTheirs(), "\n")
	assert.Equal(t, []string{ref + " merged in " + otherName, ref + " landed"}, lines[:2])

	// No pin names the commit of the merge yet, so the command says how to
	// add one.
	assert.Contains(t, lines[2], "The task proposed no pull request in "+p.repo+".")
	assert.Contains(t, lines[2],
		"aven-ultra close args "+ref+" --sync '<each merged commit and each pin to move>'")
	assert.Contains(t, lines[2],
		"The branch main of "+otherName+" held the merge at "+p.git(p.other, "rev-parse", "main"))
	assert.False(t, has(p.own.Worktree))
	assert.NotContains(t, p.branches(p.clone()), taskHead)

	// The sync starts the task again in the repository of the run alone.
	relaunch := p.one(p.cmd("args", ref, "--sync", "pin")).Task
	assert.Empty(t, relaunch.Repos)
	require.NotNil(t, relaunch.Resume)
	assert.Equal(t, "pin", relaunch.Resume.Sync)
	assert.True(t, has(relaunch.Worktree))
	assert.Equal(t, stateInflight, p.task(ref).State)
}

func TestSetClosedRemovesWorkInOtherRepository(t *testing.T) {
	t.Parallel()

	p := newPair(t, false, false)
	p.set(ref, stateClosed)
	assert.False(t, has(p.theirs.Worktree))
	assert.NotContains(t, p.branches(p.theirClone), taskHead)
}

func TestSetNotedNamesBranchAndCloneOfEachRepository(t *testing.T) {
	t.Parallel()

	p := newPair(t, true, true)
	p.set(ref, stateNoted)

	want := note

	for _, held := range [][2]string{{p.clone(), p.repo}, {p.theirClone, p.other}} {
		want += "\n\nIn the work clone " + held[0] + " of " + held[1] + ", the branch " + taskHead +
			" holds the work of this attempt."

		assert.Contains(t, p.branches(held[0]), taskHead)
	}

	assert.Equal(t, []string{want}, p.notes(ref))
}

// replacePairRun starts an empty run in place of the run of the fixture, and it
// adds the task again. It returns the output of init.
func (p *pairFixture) replacePairRun() string {
	p.t.Helper()

	p.run = filepath.Join(p.tmp, "second")
	out := p.init("--target", "pr", "--repo", otherBase, "--force")
	p.triage(inOther())

	return out
}

func TestLeftoverMovesTaskBranchOfOtherRepository(t *testing.T) {
	t.Parallel()

	p := newPair(t, false, true)
	p.replacePairRun()

	assert.Contains(t, p.refused("next"), "the branch "+taskHead+" in "+p.theirClone+", 1 commit ahead of main")

	// No landing proposed that branch as a pull request.
	assert.Contains(t, p.refused("leftover", ref, "--pr", otherName+"=merged"), ref+" has no branch that a landing"+
		" proposed as a pull request in "+otherName+", so the command takes no --pr flag for it")
	assert.Contains(t, p.branches(p.theirClone), taskHead)

	assert.Contains(t, p.cmd("leftover", ref),
		"renamed the branch "+taskHead+" in "+p.theirClone+" to kept/"+ref+"-")
	assert.Equal(t, []string{ref}, p.next())
}

func TestLeftoverMovesPullRequestBranchOfOtherRepository(t *testing.T) {
	t.Parallel()

	p := newPair(t, true, true)
	require.Zero(t, p.land().status)

	// The new run records the branch of each pull request of the task.
	lines := strings.Split(p.replacePairRun(), "\n")
	assert.Contains(t, lines, ref+" "+prHead)
	assert.Contains(t, lines, ref+" "+theirHead+" repo="+p.other)

	message := p.refused("next")
	assert.Contains(t, message, "the branch "+theirHead+" in "+p.theirClone+" that a landing proposed")
	assert.Contains(t, message, "--pr NAME=STATE")

	// The command takes one flag per branch of a pull request.
	assert.Contains(t, p.refused("leftover", ref, "--pr", "none"), "only with the --pr flag")

	p.mergeTheirs()

	out := p.cmd("leftover", ref, "--pr", "none", "--pr", otherName+"=merged")
	assert.Contains(t, out, "deleted the branch "+theirHead+" in "+p.theirClone+", whose change main holds")
	assert.Contains(t, out, "renamed the branch "+prHead+" to kept/"+ref+"-")
	assert.Contains(t, out, "has no leftover work")
	assert.NotContains(t, p.branches(p.theirClone), theirHead)
	assert.Equal(t, statePending, p.task(ref).State)
}

func TestInitMovesTaskOnlyWithItsRepository(t *testing.T) {
	t.Parallel()

	first := newGitFixture(t).in("first")
	first.git(first.initOther(), "branch", "dev")
	first.triage(inOther())
	first.next()
	first.changeSkill("SKILL.md")

	second := first.in("second")
	second.run = filepath.Join(first.tmp, "second")

	// The task starts from the base branch of its repository.
	for _, flags := range [][]string{{}, {"--repo", otherName + "=dev"}} {
		assert.Contains(t, second.refused(append([]string{"init", "--run", second.run, "--target", "pr"}, flags...)...),
			"lacks the flags --repo "+otherBase)
	}

	second.init("--target", "pr", "--repo", otherBase)
	assert.Equal(t, map[string]string{ref: stateInflight}, second.states())
}

func TestInitNamesBothPathsOfMovedRepository(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// move gives the repository its new path, and restore gives it the
		// earlier path again. Both take the earlier path and the new path.
		move    func(f *fixture, before, after string)
		restore func(f *fixture, before, after string)
	}{
		"a symlink at the earlier path": {
			move: func(f *fixture, before, after string) {
				require.NoError(f.t, os.MkdirAll(filepath.Dir(after), 0o755))
				require.NoError(f.t, os.Rename(before, after))
				require.NoError(f.t, os.Symlink(after, before))
			},
			restore: func(f *fixture, before, after string) {
				require.NoError(f.t, os.Remove(before))
				require.NoError(f.t, os.Rename(after, before))
			},
		},
		"another repos directory": {
			move: func(f *fixture, before, after string) {
				f.git(f.tmp, "clone", "-q", before, after)

				f.env[reposDir] = filepath.Dir(after)
			},
			restore: func(f *fixture, before, _ string) { f.env[reposDir] = filepath.Dir(before) },
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			first := newGitFixture(t).in("first")
			before := first.initOther()
			first.triage(inOther())
			first.next()
			first.changeSkill("SKILL.md")

			second := first.in("second")
			second.run = filepath.Join(first.tmp, "second")
			after := filepath.Join(first.tmp, "moved", otherName)
			tc.move(second, before, after)

			message := second.refused("init", "--run", second.run, "--target", "pr", "--repo", otherBase)
			assert.Contains(t, message, "the earlier run holds the repository "+otherName+" at "+before+
				", but the new run holds it at "+after+". To move the tasks to the new run, restore the main checkout of "+
				otherName+" at "+before+". ")
			assert.NotContains(t, message, "lacks the flags")

			tc.restore(second, before, after)
			second.init("--target", "pr", "--repo", otherBase)
			assert.Equal(t, map[string]string{ref: stateInflight}, second.states())
		})
	}
}

func TestReposRefusal(t *testing.T) {
	t.Parallel()

	x := &otherRepo{Path: "/x", Base: "main"}
	y := &otherRepo{Path: "/y", Base: "dev"}

	const restore = ". " + restoreHelp

	tests := map[string]struct {
		before  map[string]*otherRepo
		after   map[string]*otherRepo
		wantWhy string
		wantFix string
	}{
		"both runs hold the repositories": {
			before: map[string]*otherRepo{"x": x, "y": y},
			after:  map[string]*otherRepo{"x": x, "y": y},
		},
		"neither run holds the repositories": {},
		"only the earlier run holds the repositories": {
			before:  map[string]*otherRepo{"x": x, "y": y},
			wantWhy: "the new run lacks the flags --repo x=main --repo y=dev",
			wantFix: "pass --repo x=main --repo y=dev",
		},
		"another base branch": {
			before:  map[string]*otherRepo{"x": x},
			after:   map[string]*otherRepo{"x": {Path: "/x", Base: "dev"}},
			wantWhy: "the new run lacks the flags --repo x=main",
			wantFix: "pass --repo x=main",
		},
		"another path": {
			before:  map[string]*otherRepo{"x": x},
			after:   map[string]*otherRepo{"x": {Path: "/new/x", Base: "main"}},
			wantWhy: "the earlier run holds the repository x at /x, but the new run holds it at /new/x",
			wantFix: "restore the main checkout of x at /x" + restore,
		},
		"other paths of both repositories": {
			before: map[string]*otherRepo{"x": x, "y": y},
			after:  map[string]*otherRepo{"x": {Path: "/new/x", Base: "main"}, "y": {Path: "/new/y", Base: "dev"}},
			wantWhy: "the earlier run holds the repository x at /x, but the new run holds it at /new/x, and" +
				" the earlier run holds the repository y at /y, but the new run holds it at /new/y",
			wantFix: "restore the main checkout of x at /x and restore the main checkout of y at /y" + restore,
		},
		"another path and another base branch": {
			before: map[string]*otherRepo{"x": x},
			after:  map[string]*otherRepo{"x": {Path: "/new/x", Base: "dev"}},
			wantWhy: "the new run lacks the flags --repo x=main, and the earlier run holds the repository x at /x," +
				" but the new run holds it at /new/x",
			wantFix: "pass --repo x=main and restore the main checkout of x at /x" + restore,
		},
		"only the new run holds the repositories": {
			after:   map[string]*otherRepo{"x": x, "y": {Path: "/y", Base: "dev", Check: "make"}},
			wantWhy: "the earlier run does not hold x y",
			wantFix: "leave out --repo x=main --repo y=dev --repo-check y=CMD",
		},
		"each run holds one of the repositories": {
			before:  map[string]*otherRepo{"x": x},
			after:   map[string]*otherRepo{"y": y},
			wantWhy: "the new run lacks the flags --repo x=main, and the earlier run does not hold y",
			wantFix: "pass --repo x=main and leave out --repo y=dev",
		},
		"a repository that no task changes": {
			after: map[string]*otherRepo{"z": {Path: "/z", Base: "main"}},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			st := &state{
				Config: config{Repos: tc.before},
				Tasks:  map[string]*task{ref: {State: stateInflight, Repos: map[string]*taskRepo{"x": {}, "y": {}}}},
			}

			why, fix := st.reposRefusal(tc.after)
			assert.Equal(t, tc.wantWhy, why)
			assert.Equal(t, tc.wantFix, fix)
		})
	}
}

func TestInitMovesTaskWhoseMergedRepositoryBothRunsLack(t *testing.T) {
	t.Parallel()

	p := newPair(t, false, true)
	require.Zero(t, p.land().status)
	p.mergeTheirs()
	p.recordTheirs()

	// The landed task does not keep the repository in the run, and the sync
	// starts the task again.
	p.cmd("config", "--no-repo", otherName)
	p.cmd("args", ref, "--sync", "pin")
	require.NotEmpty(t, p.task(ref).Repos[otherName].Merged)

	p.edit(func(st *state) { st.Session = "first" })
	p.changeSkill("SKILL.md")

	second := p.in("second")
	second.run = filepath.Join(p.tmp, "second")

	// No record says from which base branch the task started there. So the
	// task does not move to a run that holds the repository.
	message := second.refused("init", "--run", second.run, "--target", "pr", "--repo", otherBase,
		"--repo-check", otherName+"=make")
	assert.Contains(t, message, "the earlier run does not hold "+otherName+". To move the tasks to the new run,"+
		" leave out --repo "+otherBase+" --repo-check "+otherName+"=CMD. To start")
	assert.NotContains(t, message, "lacks the flags")

	second.init("--target", "pr")
	assert.Equal(t, map[string]string{ref: stateInflight}, second.states())
}
