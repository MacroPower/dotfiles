package closer

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

// The results of a landing. The orchestrator reads them, and references
// name them.
const (
	// codeOK is the result of a landing that committed the task, and codePR
	// is that of a landing that proposed it as a pull request.
	codeOK = "OK"
	codePR = "PR"

	codeBranchTaken   = "BRANCHTAKEN"
	codeCheckFail     = "CHECKFAIL"
	codeCheckTimeout  = "CHECKTIMEOUT"
	codeCommitFail    = "COMMITFAIL"
	codeCommitTimeout = "COMMITTIMEOUT"
	codeConflict      = "CONFLICT"
	codeDirty         = "DIRTY"
	codeEmpty         = "EMPTY"
	codeHealthFail    = "HEALTHFAIL"
	codeLocked        = "LOCKED"
	codeLogHasRef     = "LOGHASREF"
	codeLowMemory     = "LOWMEMORY"
	codeMsgHasRef     = "MSGHASREF"
	codeNoMessage     = "NOMSG"
	codeNotBase       = "NOTBASE"
	codeNoWorktree    = "NOWORKTREE"
	codePostDirty     = "POSTDIRTY"
	codeRefInDiff     = "REFINDIFF"
	codeTreeMismatch  = "TREEMISMATCH"
	codeWorktreeDirty = "WTDIRTY"
)

// The timed steps of a landing.
const (
	stepCheck  = "check"
	stepCommit = "commit"
)

const (
	// landLock is the lock file of the landings of a run.
	landLock = "land.lock"

	// commitLock ends the name of the lock file that a landing holds from
	// its last check of the task on, as [landing.claimed] says. The name
	// starts with the ref of the task.
	commitLock = ".commit.lock"

	// failedStatus is the exit status of a failed landing.
	failedStatus = 2
)

// environment holds the causes that a landing names for a failed check or a
// failed commit, each with the pattern of the log lines that show it. Each
// cause is a failure of the environment and not a fault in the change. A
// kernel that runs out of memory kills a process. Tools report the kill as
// Killed, as signal: killed, or as the exit status 137.
var environment = []struct {
	pattern *regexp.Regexp
	cause   string
}{
	{
		regexp.MustCompile(`\bKilled\b|signal: killed|\bexit(?:ed with)? (?:status|code):? 137\b|\bError 137\b` +
			`|Cannot allocate memory`),
		"a lack of memory",
	},
	{regexp.MustCompile(`No space left on device`), "a full disk"},
}

// environmentFailure returns the failure of the environment that a log
// names, with the first line that shows it. Both texts are empty for
// another log.
func environmentFailure(log string) (string, string) {
	const most = 200

	for line := range strings.Lines(log) {
		for _, known := range environment {
			if known.pattern.MatchString(line) {
				text := []rune(strings.TrimSpace(line))

				return known.cause, string(text[:min(len(text), most)])
			}
		}
	}

	return "", ""
}

// passedCode reports whether a landing with the result ran each of its
// steps. The medians of the timed steps count only such landings.
func passedCode(code string) bool {
	return code == codeOK || code == codePR
}

// landing is one land command.
type landing struct {
	*run

	// refs matches a task ref of the run.
	refs *regexp.Regexp

	// dropped is the repository of the run when the landing leaves out its
	// pull request, as [landing.propose] says.
	dropped *place

	// times holds how long each timed step took, in seconds.
	times map[string]float64
	ref   string

	// places holds the repositories of the task whose change has not
	// merged, the repository of the run first. merged holds the names of
	// the other repositories whose pull request merged.
	places []*place
	merged []string

	// cfg is the config of the run at the start of the command. The config
	// command can change the config while the landing waits for its lock,
	// and a change applies only to the commands that start after it.
	cfg config

	// startedAt is the time of the launch whose change lands. A relaunch of
	// the task changes the time in the state.
	startedAt float64

	// next says whether the landing runs next after it passed.
	next bool
}

// landable returns the task that the land command takes. An inflight task
// has the change that its agents wrote, and an approved task waits for its
// landing. No task in another state has a change that waits for a landing,
// so the error says what a task in its state needs.
func (st *state) landable(ref string) (*task, error) {
	t, err := st.held(ref)
	if err != nil || t.inState(stateInflight, stateApproved) {
		return t, err
	}

	var hint string

	switch t.State {
	case stateProposed:
		// The branch that the landing named for the pull request already
		// holds the change of the task, so a second landing has nothing to
		// propose.
		return nil, fmt.Errorf(
			"%s is proposed, so it waits for its pull request to merge. Record the merge with the merged command. To change"+
				" the pull request, relaunch the task with the args command, and land it after its review",
			ref,
		)

	case statePending:
		hint = "The next command starts the task, and the landing follows its review"
	case stateNoted:
		hint = "To make a new attempt at the task, relaunch it with the args command, and land it after its review"
	default:
		hint = fmt.Sprintf("A %s task does not need a landing or a relaunch", t.State)
	}

	return nil, fmt.Errorf(
		"%s is %s, so it has no change that waits for a landing. The land command takes only an inflight task or an"+
			" approved task, and it changed nothing. %s", ref, t.State, hint,
	)
}

// refPattern returns the pattern of the task refs of the run.
func (st *state) refPattern() (*regexp.Regexp, error) {
	var prefixes []string

	for ref := range st.Tasks {
		prefix, _, _ := strings.Cut(ref, "-")
		prefixes = append(prefixes, regexp.QuoteMeta(prefix))
	}

	slices.Sort(prefixes)

	pattern, err := regexp.Compile(`\b(?:` + strings.Join(slices.Compact(prefixes), "|") + `)-[0-9A-Z]{4,}\b`)
	if err != nil {
		return nil, fmt.Errorf("matching the task refs: %w", err)
	}

	return pattern, nil
}

// land lands a task on the target of the run.
//
// A landing sets its task to approved before it waits for the landing lock.
// A task that waits for its landing frees its slot, and the tasks that come
// after it still wait. A failed landing that leaves no commit on the base
// branch leaves its task approved. An approved task keeps the run from its
// end. So the command refuses each task that has no change to land before
// it sets the state.
func (r *run) land(ref string, next bool) error {
	l := &landing{run: r, ref: ref, next: next, times: map[string]float64{}}

	err := r.change(func() error {
		t, err := r.st.landable(ref)
		if err != nil {
			return err
		}

		t.State = stateApproved
		l.startedAt = t.StartedAt
		l.cfg = r.st.Config
		l.refs, err = r.st.refPattern()

		return err
	})
	if err != nil {
		return err
	}

	finished, err := l.locked()
	if err != nil {
		return err
	}

	// Each failed landing returned before this line. The landing lock is
	// free here, so a queued landing does not wait for the tasks that
	// start.
	if next {
		_, err = r.fillSlots()
		if err != nil {
			return err
		}
	}

	// The landing printed each command that failed above its RESULT line.
	// The failure status sends the caller to that output.
	if !finished {
		return cli.StatusError(1) //nolint:wrapcheck // the status ends the program
	}

	return nil
}

// locked runs the landing under the landing lock. It reports whether each
// command that ends the landing passed.
func (l *landing) locked() (bool, error) {
	unlock, err := runs.Lock(filepath.Join(l.dir, landLock))
	if err != nil {
		return false, fmt.Errorf("locking the landings: %w", err)
	}

	defer unlock()

	// Another landing of the task can finish while this landing waits for
	// the lock. A finished task does not wait for memory.
	err = l.stillLandable()
	if err != nil {
		return false, err
	}

	// The wait can last long, and the base branch and the task can change
	// during it. So the landing syncs the base branch, reads the task, and
	// checks the checkouts after the wait.
	err = l.awaitMemory()
	if err != nil {
		return false, err
	}

	return l.attempt()
}

// stillLandable checks that the task still has the change that the landing
// took. Another command can change the state of the task while the landing
// waits or runs the check.
func (l *landing) stillLandable() error {
	return l.change(func() error {
		_, err := l.taken()

		return err
	})
}

// taken returns the task while it still has the change that the landing
// took. The caller holds the state of the run.
func (l *landing) taken() (*task, error) {
	t, err := l.st.landable(l.ref)
	if err != nil {
		return nil, err
	}

	return t, l.relaunched(t)
}

// relaunched returns an error when another command started the task again
// after the landing began.
//
// The agents of the new launch work in the worktree of the task, and no
// reviewer has approved their commits. A second land command can set the
// task to approved again after that launch, so the function also compares
// the start of the launch.
func (l *landing) relaunched(t *task) error {
	if t.State != stateInflight && t.StartedAt == l.startedAt {
		return nil
	}

	return fmt.Errorf(
		"another command, such as args, started %s again during this landing. So the landing stopped, and it did not commit"+
			" or propose the task. Land the task after its new launch ends approved or landable",
		l.ref,
	)
}

// claimed runs end, which commits or proposes the task, when the task still
// has the change that the landing took.
//
// The commit hooks can run for minutes, and end then removes the worktree.
// So the landing holds the commit lock of the task until end returns, and
// the args and set commands refuse a task while a landing holds that lock.
// Each command takes it while it holds the state of the run. So a relaunch
// either stops the landing or changes nothing.
func (l *landing) claimed(end func() (bool, error)) (bool, error) {
	var unlock func()

	err := l.change(func() error {
		_, err := l.taken()
		if err != nil {
			return err
		}

		unlock, err = runs.Lock(l.commitLock(l.ref))
		if err != nil {
			return fmt.Errorf("locking the commit of %s: %w", l.ref, err)
		}

		return nil
	})
	if err != nil {
		// The error ends the program, which releases a lock that it took.
		return false, err
	}

	defer unlock()

	return end()
}

// commitLock returns the path of the commit lock of a task.
func (r *run) commitLock(ref string) string {
	return filepath.Join(r.dir, ref+commitLock)
}

// refuseCommitting takes the commit lock of a task for a command that
// changes the task, and it returns the function that gives the lock back. It
// returns an error when a landing holds the lock, as [landing.claimed] says.
// command is the command that the error tells the caller to run again. The
// caller holds the state of the run.
func (r *run) refuseCommitting(ref, command string) (func(), error) {
	unlock, free, err := runs.TryLock(r.commitLock(ref))
	if err != nil {
		return nil, fmt.Errorf("locking the commit of %s: %w", ref, err)
	}

	if !free {
		unlock()

		return nil, fmt.Errorf(
			"a landing commits or proposes %s now, and it then removes the worktree of the task. The command changed"+
				" nothing. Wait until that landing ends, and take the action that it prints. When the task still needs this"+
				" command then, run %s again",
			ref,
			command,
		)
	}

	return unlock, nil
}

// attempt syncs the base branch, checks the task on it, and ends the
// landing. It starts again when the base branch of the main checkout moved
// before the commit, because the check did not run on the new commits. It
// reports whether each command that ends the landing passed.
func (l *landing) attempt() (bool, error) {
	err := l.load()
	if err != nil {
		return false, err
	}

	// Every landing that proposes a pull request leaves the main checkout
	// alone. So neither the branch nor the changes of the main checkout stop
	// it.
	pr := l.cfg.proposes()

	if !pr {
		err = l.checkMain()
		if err != nil {
			return false, err
		}
	}

	err = l.checkWorktrees()
	if err != nil {
		return false, err
	}

	live, err := l.changed()
	if err != nil {
		return false, err
	}

	err = l.checkMessages(live)
	if err != nil {
		return false, err
	}

	err = l.requireHealth("", "")
	if err != nil {
		return false, err
	}

	live, err = l.update(live, pr)
	if err != nil {
		return false, err
	}

	for _, p := range live {
		err = l.check(p)
		if err != nil {
			return false, err
		}
	}

	if pr {
		return l.claimed(func() (bool, error) { return l.propose(live) })
	}

	// Another session can fill the memory during the check. The user can drop
	// or relaunch the task during the wait, so the landing checks its state
	// again. The main checkout can change too, and a failed commit resets that
	// checkout. So the landing also checks the main checkout again.
	err = l.awaitMemory()
	if err != nil {
		return false, err
	}

	err = l.stillLandable()
	if err != nil {
		return false, err
	}

	err = l.checkMain()
	if err != nil {
		return false, err
	}

	moved, err := l.baseMoved()
	if err != nil {
		return false, err
	}

	if moved {
		// The next attempt syncs the clone and reads the merged repositories
		// again. The times hold one run of each step, because the run
		// compares them with the medians of its landings.
		clear(l.synced)
		clear(l.times)

		l.merged = nil

		return l.attempt()
	}

	return l.claimed(l.commit)
}

// baseMoved reports whether the task branch lacks the last commit of the
// base branch of the main checkout. The check then did not run on that
// commit. The base branch of the work clone does not show this, because
// another command can sync the clone during the check or the wait.
func (l *landing) baseMoved() (bool, error) {
	p := l.places[0]

	head, err := git(l.repo, "rev-parse", headRefs+p.base)
	if err != nil {
		return false, err
	}

	// git also fails here when the clone lacks the commit.
	held, err := passes(p.clone, "merge-base", "--is-ancestor", head, p.branch)

	return !held, err
}

// load reads the task and syncs its work clones. It runs after the landing
// took the lock and waited for memory, and again in each new attempt.
//
// Another landing of the task can hold the lock while this landing waits
// for it. That landing sets the task to landed or proposed. The merged
// command can also record the merge of another repository of the approved
// task while this landing waits for the lock or for memory. So load checks
// the state of the task and reads its repositories after these waits.
func (l *landing) load() error {
	return l.change(func() error {
		t, err := l.taken()
		if err != nil {
			return err
		}

		l.places, err = l.placesOf(&l.cfg, t, l.ref)

		for _, name := range slices.Sorted(maps.Keys(t.Repos)) {
			if t.Repos[name].Merged != "" {
				l.merged = append(l.merged, name)
			}
		}

		return err
	})
}

// several reports whether the task changes several repositories. A task
// whose pull request merged in another repository still counts as one.
func (l *landing) several() bool {
	return len(l.places) > 1 || len(l.merged) > 0
}

// checkMain checks the branch and the changes of the main checkout.
func (l *landing) checkMain() error {
	base := l.cfg.Base

	current, err := git(l.repo, "branch", "--show-current")
	if err != nil {
		return err
	}

	if current != base {
		return l.fail(codeNotBase, "the main checkout is not on "+base, l.facts(l.places[0]))
	}

	dirty, err := uncommitted(l.repo)
	if err != nil || dirty == "" {
		return err
	}

	f := l.facts(l.places[0])

	f.squash, f.more, err = stoppedSquash(l.repo, dirty)
	if err != nil {
		return err
	}

	return l.fail(codeDirty, dirty, f)
}

// checkWorktrees checks that each worktree of the task exists and holds no
// uncommitted change.
func (l *landing) checkWorktrees() error {
	for _, p := range l.places {
		if !exists(p.worktree) {
			return l.noWorktree(p)
		}

		dirty, err := uncommitted(p.worktree)
		if err != nil {
			return err
		}

		if dirty == "" {
			continue
		}

		f := l.facts(p)

		f.merging, err = passes(p.worktree, "rev-parse", "-q", "--verify", "MERGE_HEAD")
		if err != nil {
			return err
		}

		return l.fail(codeWorktreeDirty, dirty, f)
	}

	return nil
}

// noWorktree ends a landing that finds no worktree in one repository.
func (l *landing) noWorktree(p *place) error {
	var err error

	f := l.facts(p)

	f.hasBranch, err = branchExists(p.clone, p.branch)
	if err != nil {
		return err
	}

	if p.name == "" {
		f.commit, err = l.landedCommit()
		if err != nil {
			return err
		}
	}

	if !f.hasBranch {
		// The args command resumes the task at a review round when another
		// repository of the task holds a commit of the task. A branch that
		// does not exist then needs a sync, because no review round makes its
		// change again.
		others, err := sumCommits(l.places, p)
		if err != nil {
			return err
		}

		f.resumes = others > 0
	}

	return l.fail(codeNoWorktree, p.worktree, f)
}

// changed returns the repositories that the landing proposes or commits.
//
// The merge of the base branch can make the change of a branch empty,
// because a commit of the base branch made the same change. So the function
// first records whether each branch holds a change of its own. The action of
// the result EMPTY tells that case from a branch whose own commits change
// nothing.
//
// A task of one repository lands its branch whatever the branch holds, so
// an empty branch ends the landing with EMPTY later. A task of several
// repositories proposes each repository whose branch holds a change of its
// own, and each repository that an earlier landing proposed. The landing
// keeps its worktree and its branch in each other repository until the task
// lands.
func (l *landing) changed() ([]*place, error) {
	var live []*place

	for _, p := range l.places {
		fork, forked, err := proc.Try(p.clone, "git", "merge-base", p.base, p.branch)
		if err != nil {
			return nil, err //nolint:wrapcheck // the error names the command
		}

		same := false

		if forked {
			same, err = passes(p.clone, "diff", "--quiet", strings.TrimSpace(fork.Stdout), p.branch)
			if err != nil {
				return nil, err
			}
		}

		p.own = !same

		if !l.several() || p.own || p.proposed() {
			live = append(live, p)
		}
	}

	if len(live) == 0 {
		return nil, l.allEmpty()
	}

	return live, nil
}

// checkMessages checks the message of each repository that the change
// touches. A branch without a change of its own equals its base branch
// after the landing merges the base branch into it. So the landing proposes
// nothing there and reads no message there. The prompts tell the agents to
// write no message for a repository that the change does not touch.
func (l *landing) checkMessages(live []*place) error {
	for _, p := range live {
		if l.several() && !p.own {
			continue
		}

		data, err := os.ReadFile(p.message)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("reading the message: %w", err)
		}

		if strings.TrimSpace(string(data)) == "" {
			return l.fail(codeNoMessage, p.message, l.facts(p))
		}

		found := l.refs.FindAllString(string(data), -1)
		if len(found) > 0 {
			slices.Sort(found)

			return l.fail(codeMsgHasRef, strings.Join(slices.Compact(found), " "), l.facts(p))
		}
	}

	return nil
}

// update brings the base branch into each task branch and checks the
// result. It returns the repositories that the landing still proposes or
// commits. A landing that proposes also names each branch here, so that a
// blocked name fails the landing before the check.
func (l *landing) update(live []*place, pr bool) ([]*place, error) {
	kept := []*place{}

	for _, p := range live {
		err := l.merge(p)
		if err != nil {
			return nil, err
		}

		if pr {
			// A pull request needs a change to show. A landing that commits
			// finds an empty change when it stages the commit.
			keep, err := l.keeps(p)
			if err != nil {
				return nil, err
			}

			if !keep {
				continue
			}

			err = l.name(p)
			if err != nil {
				return nil, err
			}
		}

		kept = append(kept, p)
	}

	if len(kept) == 0 {
		return nil, l.allEmpty()
	}

	return kept, nil
}

// merge brings the base branch into the task branch, so that the check runs
// on the tree that the commit or the pull request records. Then it checks
// that the change adds no task ref.
func (l *landing) merge(p *place) error {
	current, err := passes(p.clone, "merge-base", "--is-ancestor", p.base, p.branch)
	if err != nil {
		return err
	}

	if !current {
		err = l.mergeBase(p)
		if err != nil {
			return err
		}
	}

	diff, err := git(p.clone, "diff", "-U0", p.base+"..."+p.branch)
	if err != nil {
		return err
	}

	var added []string

	for line := range strings.Lines(diff) {
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") && l.refs.MatchString(line) {
			added = append(added, line)
		}
	}

	if len(added) > 0 {
		return l.fail(codeRefInDiff, firstLines(added), l.facts(p))
	}

	return nil
}

// mergeMessage returns the message of a merge of the base branch into a
// task branch. The default message of git names the task branch, and that
// name holds the task ref.
func mergeMessage(base string) string {
	return "Merge branch '" + base + "'"
}

// mergeBase merges the base branch into the worktree. A landing that
// proposes a pull request leaves the merge commit for the push.
func (l *landing) mergeBase(p *place) error {
	// Another git process can hold the lock file of the index of the
	// worktree for a moment. git then changes nothing, and the merge runs
	// again.
	step, lock, err := l.unlockedStep(p.stepLog("merge"), p.worktree,
		"git", "merge", "--no-verify", "--no-edit", "-m", mergeMessage(p.base), p.base)
	if err != nil {
		return err
	}

	f := l.facts(p)

	if lock != "" {
		f.lock = lock

		return l.fail(codeLocked, step.tail(), f)
	}

	if step.passed() {
		return nil
	}

	files, err := git(p.worktree, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return err
	}

	_, err = passes(p.worktree, "merge", "--abort")
	if err != nil {
		return err
	}

	return l.fail(codeConflict, cmp.Or(files, step.tail()), f)
}

// keeps reports whether a landing proposes the task in a repository after
// the merge of the base branch. A branch can then hold no change against
// its base branch.
//
// A commit of the base branch of another repository can have made the
// change of the task there. The landing then proposes the other
// repositories of the task. An earlier landing can also have proposed the
// task there, and the landing then ends with EMPTY.
//
// The user can merge the pull request of the repository of the run early,
// and a fix can revert the change there. The other repositories can still
// hold a change. So the landing proposes them, and the merged command
// records that pull request after theirs.
func (l *landing) keeps(p *place) (bool, error) {
	same, err := passes(p.clone, "diff", "--quiet", p.base, p.branch)

	switch {
	case err != nil:
		return false, err
	case !same:
		return true, nil
	case l.several() && !p.proposed():
		return false, nil
	case l.several() && p.name == "":
		l.dropped = p

		return false, nil
	}

	return false, l.emptied(p, p.own, "", false)
}

// name names the pull request branch of the task in one repository. An
// earlier landing of the task can have named it. The push publishes each
// commit of the branch with its message, so the function first refuses a
// commit message that holds a task ref.
func (l *landing) name(p *place) error {
	// Each text holds the short ID of one commit and its message.
	log, err := git(p.clone, "log", "-z", "--format=%h %B", p.base+".."+p.branch)
	if err != nil {
		return err
	}

	var named []string

	for text := range strings.SplitSeq(log, "\x00") {
		if l.refs.MatchString(text) {
			first, _, _ := strings.Cut(text, "\n")
			named = append(named, first)
		}
	}

	if len(named) > 0 {
		return l.fail(codeLogHasRef, firstLines(named), l.facts(p))
	}

	p.head = p.record.Branch
	if p.head != "" {
		return nil
	}

	// The clone holds the local branches of the task, and the main checkout
	// holds the remote branches that it fetched.
	taken, err := knownBranches(p.clone)
	if err != nil {
		return err
	}

	fetched, err := knownBranches(p.main)
	if err != nil {
		return err
	}

	taken = append(taken, fetched...)

	message, err := os.ReadFile(p.message)
	if err != nil {
		return fmt.Errorf("reading the message: %w", err)
	}

	p.head = prBranch(string(message), taken)

	f := l.facts(p)

	f.held = above(p.head, taken)
	if f.held == "" {
		return nil
	}

	return l.fail(codeBranchTaken, fmt.Sprintf(
		"a local branch or a remote branch has the name %s, and git keeps no branch below the name of another branch. So %s"+
			" blocks the branch %s of the pull request. Rename or delete each branch %s, and land again",
		f.held,
		f.held,
		p.head,
		f.held,
	), f)
}

// check runs the check of one repository in the worktree of the task.
func (l *landing) check(p *place) error {
	if p.check == "" {
		return nil
	}

	step, err := l.timed(stepCheck, p.stepLog(stepCheck), p.worktree, "sh", "-c", p.check)
	if err != nil {
		return err
	}

	f := l.facts(p)
	f.step, f.log = stepCheck, step.log

	if step.stopped {
		return l.fail(codeCheckTimeout, l.overran(stepCheck, step), f)
	}

	if !step.passed() {
		return l.failedStep(codeCheckFail, step, f)
	}

	dirty, err := uncommitted(p.worktree)
	if err != nil || dirty == "" {
		return err
	}

	return l.fail(codeWorktreeDirty, "the check changed files:\n"+dirty, f)
}

// stepLog returns the name of the log of a step in one repository. The log
// of another repository also takes the name of that repository, such as
// x.check for the check of the repository x.
func (p *place) stepLog(step string) string {
	if p.name == "" {
		return step
	}

	return p.name + "." + step
}

// logged runs a step whose log takes the given name.
func (l *landing) logged(name, dir string, limit time.Duration, args ...string) (*stepResult, error) {
	return runStep(dir, filepath.Join(l.dir, logsDir, l.ref+"."+name+".log"), limit, args...)
}

// unlockedStep runs a logged git command again while another git process
// holds the lock file of an index, as [unlocked] says. It returns the lock
// file that the last run could not take.
func (l *landing) unlockedStep(name, dir string, args ...string) (*stepResult, string, error) {
	var step *stepResult

	lock, err := unlocked(func() (string, error) {
		var err error

		step, err = l.logged(name, dir, 0, args...)
		if err != nil || step.passed() {
			return "", err
		}

		return heldLock(step.text()), nil
	})

	return step, lock, err
}

// timed runs a logged step under the step timeout of the run. It adds how
// long the step took to the times. The checks of all the repositories of a
// task add to one time.
func (l *landing) timed(step, name, dir string, args ...string) (*stepResult, error) {
	limit := time.Duration(l.cfg.stepTimeout() * float64(time.Second))
	began := time.Now()

	result, err := l.logged(name, dir, limit, args...)

	const tenth = 10

	l.times[step] = math.Round((l.times[step]+time.Since(began).Seconds())*tenth) / tenth

	return result, err
}

// overran returns what a landing prints about a timed step that it
// stopped.
func (l *landing) overran(name string, step *stepResult) string {
	return strings.TrimRight(fmt.Sprintf(
		"the %s ran longer than the step timeout of %s, so the landing stopped it, see %s\n%s",
		name, span(l.cfg.stepTimeout()), step.log, step.tail(),
	), "\n ")
}

// failedStep ends a landing whose check or commit failed. The output names
// the failure of the environment that the log of the step shows. The run
// then counts the landing by that cause.
func (l *landing) failedStep(code string, step *stepResult, f *facts) error {
	err := l.requireHealth(f.step, step.log)
	if err != nil {
		return err
	}

	detail := step.tail()

	cause, line := environmentFailure(step.text())
	if cause != "" {
		f.cause, f.reason = cause, cause
		detail = strings.TrimSpace(fmt.Sprintf("%s\nthe log of the %s names %s: %s", detail, f.step, cause, line))
	}

	return l.fail(code, detail, f)
}

// requireHealth fails the landing when the health command fails.
//
// The check and the commit hooks cannot run when the health command fails.
// So a failed check or a failed commit then does not show that the task
// needs a change. step names the failed step that the health command runs
// after, and log is the log of that step. Without a step, the health
// command runs before the merge. The run counts only the landings whose
// health command failed after a step.
func (l *landing) requireHealth(step, log string) error {
	if l.cfg.Health == "" {
		return nil
	}

	result, err := l.logged("health", l.repo, 0, "sh", "-c", l.cfg.Health)
	if err != nil || result.passed() {
		return err
	}

	f := l.facts(l.places[0])
	f.step, f.log, f.uncounted = step, log, step == ""

	when := "before the merge"
	if step != "" {
		when = fmt.Sprintf("after the %s failed, see %s", step, log)
	}

	detail := fmt.Sprintf("the health command failed %s\n%s", when, result.tail())

	return l.fail(codeHealthFail, strings.TrimRight(detail, "\n "), f)
}

// landedCommit returns the commit of the task that the base branch holds,
// or an empty text. A landing records the commit that it adds to the base
// branch before it removes the worktree. So a landing that stops after its
// commit leaves the record, and a later landing of the task finds it.
func (l *landing) landedCommit() (string, error) {
	commit := l.st.Tasks[l.ref].Commit
	if commit == "" {
		return "", nil
	}

	held, err := passes(l.repo, "merge-base", "--is-ancestor", commit, l.cfg.Base)
	if err != nil || !held {
		return "", err
	}

	return git(l.repo, "rev-parse", "--short", commit)
}

// allEmpty ends a landing whose task changes several repositories and holds
// a change in none of them.
func (l *landing) allEmpty() error {
	texts := make([]string, 0, len(l.places))
	own := false

	for _, p := range l.places {
		texts = append(texts, fmt.Sprintf("%s of %s holds no change against %s", p.branch, p.clone, p.base))
		own = own || p.own
	}

	return l.emptied(l.places[0], own, strings.Join(texts, "\n"), true)
}

// emptied ends a landing whose task branch holds no change against the base
// branch. own says whether a branch held a change of its own before the
// landing merged the base branch into it.
//
// all says that no repository of a task of several repositories holds a
// change. The facts then name the main checkout and the base branch of each
// repository whose branch held a change of its own, because a commit of
// that base branch made the change. They also name the worktree and the
// base branch of each repository whose branch holds a commit that its base
// branch lacks.
func (l *landing) emptied(p *place, own bool, detail string, all bool) error {
	var err error

	f := l.facts(p)
	f.own, f.url, f.all = own, p.record.PR, all

	if p.name == "" {
		f.commit, err = l.landedCommit()
		if err != nil {
			return err
		}
	}

	for _, q := range l.places {
		if !all {
			break
		}

		if q.own {
			f.owners = append(f.owners, checkoutBase{q.main, q.base})
		}

		n, err := q.commits()
		if err != nil {
			return err
		}

		if n > 0 {
			f.resets = append(f.resets, checkoutBase{q.worktree, q.base})
		}
	}

	return l.fail(
		codeEmpty, cmp.Or(detail, fmt.Sprintf("%s holds no change against %s", p.branch, p.base)), f,
	)
}

// record records the landing with its result, and it prints its times. It
// returns the count of the failed landings of the task with the same
// reason. The count is 1 without a reason.
//
// The command prints the RESULT line after this function returns. So the
// function reports a state file that it cannot write, such as on a full
// disk, and returns.
func (l *landing) record(code, reason string) int {
	if len(l.times) == 0 && reason == "" {
		return 1
	}

	typical, n := map[string]float64{}, 1

	err := l.change(func() error {
		if len(l.times) > 0 {
			typical = medians(l.st.Landings)
			l.st.Landings = append(l.st.Landings, landingRecord{Ref: l.ref, Result: code, Times: l.times})
		}

		if reason != "" {
			t := l.st.Tasks[l.ref]
			if t.Failures == nil {
				t.Failures = map[string]int{}
			}

			t.Failures[reason]++
			n = t.Failures[reason]
		}

		return nil
	})
	if err != nil {
		l.printf("the run did not record this landing: %v", err)
	}

	if len(l.times) > 0 {
		l.printf("TIMES %s", timesText(l.times, typical))
	}

	for _, step := range slowSteps(l.times, typical) {
		l.printf(
			"SLOW the %s took %s, more than twice its median of %s. Find the cause before you start another landing. A build"+
				" cache that evicted its content is a common cause, and %s status prints the free space of each watched file"+
				" system.",
			step,
			span(l.times[step]),
			span(typical[step]),
			program,
		)
	}

	return n
}

// fail ends a failed landing with its ACTION line and its RESULT line. The
// RESULT line comes last, so the end of the output shows it however long
// the detail is.
//
// The run counts the failed landings of the task by the reason of the
// facts, which defaults to the result.
//
// A relaunched task gets the error of [landing.relaunched] instead. The
// agents of the new launch can cause the failure, such as with a file that
// they have not committed. The ACTION line of the result then sends the
// caller into their worktree. The function ignores a state file that it
// cannot read, because the caller still needs the result.
func (l *landing) fail(code, detail string, f *facts) error {
	st, err := loadState(l.dir)
	if err == nil && st.Tasks[l.ref] != nil {
		err = l.relaunched(st.Tasks[l.ref])
		if err != nil {
			return err
		}
	}

	if detail != "" {
		l.printf("%s", detail)
	}

	f.code = code

	reason := cmp.Or(f.reason, code)
	if f.uncounted {
		reason = ""
	}

	f.n = l.record(code, reason)

	err = l.printAction(f.action())
	if err != nil {
		return err
	}

	l.printf("RESULT %s %s", l.ref, code)

	return cli.StatusError(failedStatus) //nolint:wrapcheck // the status ends the program
}

// finish runs a command that ends the landing, and it reports whether the
// command passed.
//
// The base branch holds the commit of the task by then, or the task branch
// has the name of its pull request. So the landing does not stop at a
// failed command. It prints the command, quoted for a shell, and the output
// of the command. Then it prints the text that left returns, which says
// what the command left and what the caller does about it.
func (l *landing) finish(left func() (string, error), dir string, args ...string) (bool, error) {
	out, ok, err := proc.Try(dir, args[0], args[1:]...)
	if err != nil || ok {
		return ok, err //nolint:wrapcheck // the error names the command
	}

	text, err := left()
	if err != nil {
		return false, err
	}

	l.printf("%s\n%s", strings.TrimRight(proc.Join(args...)+" failed:\n"+out.Stdout+out.Stderr, "\n "), text)

	return false, nil
}

// again is what a landing tells its caller to do about a git command that
// failed after the landing committed or named the branch of its task.
const again = "Repair the cause of the error, and run the git command again."

// What git left of a worktree that it did not remove.
const (
	leftWorktree  = "worktree"
	leftDirectory = "directory"
)

// removeWorktree removes the worktree of the task in one repository, and it
// returns what git left. The text is empty when git removed the worktree.
// It is leftWorktree when git still lists the worktree, and leftDirectory
// when git deleted its record of the worktree and only the directory
// remains, such as when git cannot delete a file there. A second run of the
// git command then fails, so the caller deletes the directory.
//
// did says what the landing did with the task.
func (l *landing) removeWorktree(did string, p *place) (string, error) {
	left := ""

	_, err := l.finish(func() (string, error) {
		listed, ok, err := listedWorktrees(p.clone)
		if err != nil {
			return "", err
		}

		if _, held := listed[realPath(p.worktree)]; held || !ok {
			left = leftWorktree

			return fmt.Sprintf("%s, but its worktree still exists. %s", did, again), nil
		}

		left = leftDirectory

		return did + ", and git no longer lists its worktree, but the directory of the worktree still exists. Repair the" +
			" cause of the error, and delete the directory.", nil
	}, p.clone, "git", "worktree", "remove", "--force", p.worktree)

	return left, err
}
