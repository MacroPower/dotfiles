package closer

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
)

const (
	// readPull names the tool that reads a pull request.
	readPull = "mcp__github__pull_request_read"

	// dontSync ends an action for a task whose change does not have to meet
	// the base branch again.
	dontSync = " Do not sync the task."
)

// facts holds what the action of a landing depends on. The facts name the
// repository of the run, unless the landing fails in another repository of
// the task.
//
// The program decides what it can tell from the run, such as a second
// failure of one task. It leaves a cause that only the failing output shows
// to the caller, and it names the reference file that lists those causes.
type facts struct {
	// reference returns the path of a reference file.
	reference func(name string) string

	// dropped is the pull request that a landing left out.
	dropped *droppedPull

	code string
	ref  string

	// name is the name of another repository, and it is empty for the
	// repository of the run. repo is the main checkout, and clone is the
	// work clone.
	name     string
	base     string
	branch   string
	worktree string
	repo     string
	clone    string
	message  string

	// reason says why the landing failed. The run counts the failed
	// landings of a task by reason. It defaults to the result.
	reason string

	// step and log name a failed step and its log, and cause is the failure
	// of the environment that the log names.
	step  string
	log   string
	cause string

	// lock is the lock file that a git command could not take.
	lock string

	// commit is the commit that an earlier landing of the task left on the
	// base branch.
	commit string

	// url is the pull request that the task records.
	url string

	// head is the name of the pull request branch.
	head string

	// held is the branch that blocks that name.
	held string

	// squash is the ref of a stopped squash in the main checkout.
	squash string

	// unremoved says what git left of the worktree, as
	// [landing.removeWorktree] returns it.
	unremoved string

	// others holds each other repository in which the landing proposed the
	// task.
	others []otherPull

	// merged names the other repositories whose pull request merged.
	merged []string

	// owners and resets are the facts of [landing.emptied].
	owners []checkoutBase
	resets []checkoutBase

	// n is how many landings of the task have failed for the same reason,
	// with this landing.
	n int

	// next says whether the landing runs next.
	next bool

	// uncounted keeps the landing out of the count.
	uncounted bool

	// merging says that the worktree holds a merge that no commit finished.
	merging bool

	// more says whether the main checkout holds changes besides the stopped
	// squash.
	more bool

	// unrestored says that the landing did not restore the main checkout.
	unrestored bool

	// hasBranch says whether the branch of a missing worktree exists, and
	// resumes says whether another repository of the task holds a commit of
	// the task.
	hasBranch bool
	resumes   bool

	// own says whether an empty branch held a change of its own, and all
	// says that every repository of the task is empty.
	own bool
	all bool

	// undeleted and open say that git did not delete the branch and that
	// aven did not close its task.
	undeleted bool
	open      bool
}

// droppedPull is the branch and the pull request that a landing left out
// in the repository of the run.
type droppedPull struct {
	branch string
	url    string
}

// otherPull is another repository in which a landing proposed the task.
type otherPull struct {
	name      string
	clone     string
	worktree  string
	head      string
	url       string
	unremoved string
}

// checkoutBase is a checkout and the base branch of its repository.
type checkoutBase struct {
	checkout string
	base     string
}

// facts returns the facts of the landing that name one repository of the
// task.
func (l *landing) facts(p *place) *facts {
	return &facts{
		reference: l.skill.Reference, ref: l.ref, next: l.next, merged: l.merged,
		name: p.name, base: p.base, branch: p.branch, worktree: p.worktree, repo: p.main, clone: p.clone,
		message: p.message,
	}
}

// command returns a command of the program on the task.
func (f *facts) command(name, rest string) string {
	return strings.TrimSpace(program + " " + name + " " + f.ref + " " + rest)
}

// action returns what the caller does after a landing with the result
// code. The caller runs each command of an action in a shell. So the action
// quotes each path and each branch name of a command. A path that only the
// words around the command name, such as the main checkout that the command
// runs in, remains unquoted.
func (f *facts) action() string {
	text := f.result()
	if f.name == "" || passedCode(f.code) {
		return text
	}

	return fmt.Sprintf(
		"The landing failed in the repository %s, in the worktree %s of the clone %s, on the branch %s. %s",
		f.name, f.worktree, f.clone, f.branch, text,
	)
}

// result returns the action for the result of the landing.
func (f *facts) result() string {
	switch f.code {
	case codeOK, codePR:
		return f.passed()
	case codePostDirty:
		return fmt.Sprintf(
			"The task landed, and the main checkout %s then held a change that the commit did not record. Stop landing,"+
				" find the cause, and repair the checkout before the next landing. %sThen run %s next, because this landing"+
				" did not run it. Do not land the task again.",
			f.repo,
			f.repairs(),
			program,
		)

	case codeConflict:
		return f.conflict()
	case codeCheckFail, codeCommitFail:
		return f.failedStep()
	case codeCheckTimeout, codeCommitTimeout:
		return f.stoppedStep()
	case codeHealthFail:
		return f.unhealthy()
	case codeLocked:
		return f.locked()
	case codeLowMemory:
		return f.lowMemory()
	case codeNoWorktree:
		return f.noWorktree()
	case codeEmpty:
		return f.empty()
	case codeDirty:
		return f.dirty()
	case codeNotBase, codeTreeMismatch:
		return f.badCheckout()
	default:
		return f.rejected()
	}
}

// rejected returns the action for a landing that refused the content or the
// names of a branch.
func (f *facts) rejected() string {
	const commit = " with git add -A and git commit --no-verify, and land again."

	switch f.code {
	case codeWorktreeDirty:
		if f.merging {
			return f.unfinishedMerge()
		}

		return "The worktree " + f.worktree + " holds changes that the task branch lacks. Delete probe files and built" +
			" binaries there, commit real changes" + commit

	case codeRefInDiff:
		return "Remove each task ref from the lines that the change adds in " + f.worktree + ", commit" + commit
	case codeMsgHasRef:
		return "Remove each task ref from " + f.message + ", and land again."
	case codeNoMessage:
		return fmt.Sprintf(
			"%s does not exist or holds no text. Relaunch the task with %s. The sync agent then writes the message, and a"+
				" reviewer checks it. Land the task again after its launch ends approved or landable.%s",
			f.message,
			f.command("args", "--sync '<a reason that asks for the commit message of the whole change>'"),
			f.again(),
		)

	case codeLogHasRef:
		// The landing checks the message file for task refs before it checks
		// the commit messages of the branch. So the one commit takes that file
		// as its message, and the pull request shows the message of the
		// change.
		return fmt.Sprintf(
			"The push publishes each commit of the task branch with its message. Replace the commits of the branch with one"+
				" commit that holds the message of the task: cd %s && git reset --soft \"$(git merge-base %s HEAD)\" && git"+
				" commit -q --no-verify -F %s. Then land again. When the remote holds the branch already, set"+
				" force_with_lease on the next push.",
			proc.Quote(f.worktree),
			proc.Quote(f.base),
			proc.Quote(f.message),
		)
	}

	// The result is BRANCHTAKEN.
	if f.held == "" {
		return "Another command created a branch with the name of the pull request branch during the check. Land again, and" +
			" the next landing names a free branch."
	}

	return fmt.Sprintf(
		"Ask the user whether to rename or delete the branch %s, and land again after the user does.", f.held,
	)
}

func (f *facts) syncCommand() string {
	return f.command("args", "--sync '<reason and failing output>'")
}

func (f *facts) noteCommand() string {
	return f.command("set", "noted --note '<reason>'")
}

// again returns what follows the sync of a task that failed for the same
// reason before. The orchestrator notes a task when a second sync fails for
// the same reason. At most one sync follows each failure, so the note can
// follow only the third failure.
func (f *facts) again() string {
	const third = 3

	if f.n < third {
		return ""
	}

	return fmt.Sprintf(
		"%s When the last two syncs of the task failed for the same reason, note the task in place of another sync: %s.",
		f.counted(),
		f.noteCommand(),
	)
}

// counted says how often the task has ended in the result.
func (f *facts) counted() string {
	return fmt.Sprintf(" The task has ended in %s %d times.", f.code, f.n)
}

// conflict returns the action for a merge or a squash that failed. The
// program cannot tell an easy conflict from one that needs a design choice,
// so the caller reads each conflict and judges it. The landing undid the
// merge, so the action gives the command that repeats it in the worktree.
func (f *facts) conflict() string {
	return fmt.Sprintf(
		"The base branch %s moved under the task, and the landing undid the merge. Repeat it with %s, and read each conflict."+
			" When you can keep both sides of each conflict without a design choice, or when git reports no conflict, finish"+
			" the merge yourself as %s says for %s, and land again. Otherwise undo the merge with %s, and sync the task:"+
			" relaunch it with %s, and land it again after its launch ends approved or landable.%s",
		f.base,
		f.inWorktree("git", "merge", "--no-verify", "-m", mergeMessage(f.base), f.base),
		f.reference("landing.md"),
		f.code,
		f.undoMerge(),
		f.syncCommand(),
		f.again(),
	)
}

// inWorktree returns a shell command that runs in the worktree.
func (f *facts) inWorktree(command ...string) string {
	return "cd " + proc.Quote(f.worktree) + " && " + proc.Join(command...)
}

// undoMerge returns the command that undoes an unfinished merge in the
// worktree.
func (f *facts) undoMerge() string {
	return f.inWorktree("git", "merge", "--abort")
}

// unfinishedMerge returns the action for a worktree that holds an
// unfinished merge, such as after a session stopped while it resolved a
// conflict. Its files can hold conflict markers, so the caller must not
// commit them. The next landing repeats the merge and reports each conflict.
func (f *facts) unfinishedMerge() string {
	return fmt.Sprintf(
		"The worktree %s holds an unfinished merge, such as from a session that stopped while it resolved a conflict. Do not"+
			" commit the files, because they can hold conflict markers. Undo the merge with %s, and land again. The next"+
			" landing repeats the merge and reports each conflict.",
		f.worktree,
		f.undoMerge(),
	)
}

// unremovedRepair returns the repair of the git command that did not remove
// one worktree of a task. merged is the merged command that fails until git
// removes the worktree, for a landing with the result PR.
func (f *facts) unremovedRepair(unremoved, worktree, clone, head, merged string) string {
	path := proc.Quote(worktree)

	switch unremoved {
	case leftWorktree:
		text := fmt.Sprintf(
			"git did not remove the worktree %s. Repair the cause that the error of git names, and run git worktree remove"+
				" --force %s again in the clone %s. When git then answers that %s is not a working tree, delete the directory"+
				" with rm -rf %s. ",
			worktree,
			path,
			clone,
			worktree,
			path,
		)
		if f.code == codePR {
			text += fmt.Sprintf(
				"Until the worktree goes, %s fails, because the worktree has the branch %s checked out, and git deletes no"+
					" such branch. ",
				merged,
				head,
			)
		}

		return text

	case leftDirectory:
		return fmt.Sprintf(
			"git deleted its record of the worktree %s, but the directory stays. Repair the cause that the error of git"+
				" names, and delete the directory with rm -rf %s. ",
			worktree,
			path,
		)

	default:
		return ""
	}
}

// repairs returns the repair of each command that failed at the end of a
// landing, in the order of the output. The task landed or waits as proposed
// when one of these commands fails.
func (f *facts) repairs() string {
	// The branch of a repository in which the landing proposed nothing keeps
	// its name.
	head := cmp.Or(f.head, f.branch)

	var text strings.Builder

	text.WriteString(f.unremovedRepair(f.unremoved, f.worktree, f.clone, head, f.command("merged", "")))

	if f.undeleted {
		// git keeps the branch that a worktree has checked out, and the
		// worktree of the task has the task branch checked out.
		first := "Repair the cause that the error of git names"
		if f.unremoved == leftWorktree {
			first = "Remove the worktree first, because it keeps the branch"
		}

		fmt.Fprintf(
			&text,
			"git did not delete the branch %s. %s, and then run git branch -q -D %s in the clone %s. ",
			f.branch, first, proc.Quote(f.branch), f.clone,
		)
	}

	if f.open {
		fmt.Fprintf(
			&text,
			"The aven task is still open, because its aven command failed. Run aven edit %s --status done. ", f.ref,
		)
	}

	for _, o := range f.others {
		text.WriteString(
			f.unremovedRepair(o.unremoved, o.worktree, o.clone, o.head, f.command("merged", "--repo "+o.name)),
		)
	}

	return text.String()
}

// passed returns the action for a landing that passed.
func (f *facts) passed() string {
	text := f.repairs()

	if f.next {
		text += "Start one agent per object of the list that follows the RESULT line, and pass each field of the object to" +
			" the Agent tool as it stands. Skip each object whose task you relaunched after this landing started. When an" +
			" error follows the RESULT line in place of the list, the landing passed and next failed. Then repair the cause" +
			" of the error, and run " + program + " next."
	} else {
		text += "Run " + program + " next, which starts each task that this landing lets start."
	}

	switch {
	case f.code != codePR:
		return text
	case len(f.others) > 0:
		return text + " " + f.otherSteps()
	case f.url != "":
		return fmt.Sprintf(
			"%s The task records the pull request %s. Read its state before you push, and act on that state as %s says.",
			text,
			f.url,
			f.reference("pull-requests.md"),
		)

	default:
		return fmt.Sprintf(
			"%s Then push the branch %s and open its pull request, as %s says.",
			text,
			f.head,
			f.reference("pull-requests.md"),
		)
	}
}

// otherSteps returns what a caller does after a landing that proposed a
// task in other repositories. The caller pushes each branch in its
// repository and opens each pull request. The pull request of the
// repository of the run merges last, because its change can depend on the
// changes of the other repositories, such as with a pin to a commit.
func (f *facts) otherSteps() string {
	var recorded []string

	for _, o := range f.others {
		recorded = append(recorded, o.url)
	}

	recorded = slices.DeleteFunc(append(recorded, f.url), func(url string) bool { return url == "" })
	read := ""

	switch len(recorded) {
	case 0:
	case 1:
		read = fmt.Sprintf(
			" The task records the pull request %s. Read its state before you push its branch, and act on that state.",
			recorded[0],
		)

	default:
		read = fmt.Sprintf(
			" The task records the pull requests %s. Read the state of each of them before you push its branch, and act on"+
				" that state.",
			strings.Join(recorded, " and "),
		)
	}

	own := fmt.Sprintf(" The task holds no change in %s, so the RESULT line names no branch.", f.repo)
	if f.head != "" {
		own = fmt.Sprintf(
			" The RESULT line names the branch %s of %s. Its pull request merges after the pull requests of the REPO lines, so"+
				" open it last and tell the user that order.",
			f.head,
			f.repo,
		)
	}

	return fmt.Sprintf(
		"Then push the branch of each REPO line from the clone that its path names, and open its pull request against its"+
			" base branch, as %s says.%s%s%s",
		f.reference("repositories.md"),
		own,
		f.droppedSteps(),
		read,
	)
}

// droppedSteps returns what a caller does about the pull request that a
// landing left out, or an empty text.
//
// The branch of the repository of the run holds no change against the base
// branch when the user merged that pull request before the other pull
// requests of the task, or when a fix reverted the change there. The task
// keeps the branch and the pull request, and the merged command records
// that pull request after the others.
func (f *facts) droppedSteps() string {
	if f.dropped == nil {
		return ""
	}

	name, url := f.dropped.branch, f.dropped.url
	merged := "a pull request of " + name
	read := fmt.Sprintf(
		" The task records no pull request there. When the remote holds an open pull request of %s, close it.", name,
	)

	if url != "" {
		merged = "its pull request"
		read = fmt.Sprintf(
			" Read the state of %s with %s, and close it when it is open. Push nothing to it.", url, readPull,
		)
	}

	return fmt.Sprintf(
		" An earlier landing proposed the task in %s on the branch %s, which now holds no change against %s. So %s merged,"+
			" or the task no longer changes %s.%s After the pull requests of the REPO lines merge, run %s, which lands the"+
			" task. Do not set the task to landed or closed.",
		f.repo,
		name,
		f.base,
		merged,
		f.repo,
		read,
		f.command("merged", ""),
	)
}

// failedStep returns the action for a failed check or a failed commit.
func (f *facts) failedStep() string {
	landing := f.reference("landing.md")

	switch {
	case f.cause == "":
		text := fmt.Sprintf(
			"The %s failed, which does not show that the task must change. Find the cause in the failing output and in %s. Act"+
				" on that cause as %s says for %s.",
			f.step,
			f.log,
			landing,
			f.code,
		)
		if f.n > 1 {
			text += f.counted()
		}

		return text

	// The output of a failed test can hold the words that a lack of memory
	// gives, such as a test that reports a killed process. So the action
	// leaves the caller to judge whether the named line shows why the step
	// failed.
	case f.n == 1:
		return fmt.Sprintf(
			"A line of %s names %s, and the output quotes that line before this ACTION line. When that line shows why the %s"+
				" failed, the environment stopped the %s. In that case, repair the environment and land again, and do not sync"+
				" the task. When that line is only part of the output of a failed test, such as a test that reports a killed"+
				" process, find the cause in the failing output, and act on it as %s says for %s.",
			f.log,
			f.cause,
			f.step,
			f.step,
			landing,
			f.code,
		)

	default:
		return fmt.Sprintf(
			"The log of the %s names %s, and this is failed landing %d of the task with that cause. Do not land the task again."+
				" Read %s. When the log shows that the change causes the failure, such as with a test that fills the memory or"+
				" the disk, or with a failed test whose output only quotes such a line, sync the task with that log as the"+
				" reason: %s. Otherwise note the task: %s.",
			f.step,
			f.cause,
			f.n,
			f.log,
			f.syncCommand(),
			f.noteCommand(),
		)
	}
}

// stoppedStep returns the action for a step that ran longer than the step
// timeout.
func (f *facts) stoppedStep() string {
	text := ""

	if f.unrestored {
		text = fmt.Sprintf(
			"The landing did not restore the main checkout. Repair it before the next landing. Confirm that no git process"+
				" runs in %s, and remove the lock file that the error names. Then run the git command that the error names"+
				" again there, and run git clean -fd there. ",
			f.repo,
		)
	}

	text += fmt.Sprintf(
		"The landing stopped the %s, which does not show that the task must change. Find the cause in the last lines of %s."+
			" Act on that cause as %s says for %s, before you start another landing.",
		f.step,
		f.log,
		f.reference("landing.md"),
		f.code,
	)

	if f.n > 1 {
		text += fmt.Sprintf(
			"%s When the log ends at the same place as in the earlier landing, do not land the task again. Sync the task with"+
				" the log when the log shows that the change causes the wait: %s. Otherwise note the task: %s.",
			f.counted(),
			f.syncCommand(),
			f.noteCommand(),
		)
	}

	return text
}

// locked returns the action for a git command that could not take the lock
// file of an index.
func (f *facts) locked() string {
	text := fmt.Sprintf(
		"Another git process held the lock file %s for more than %s, so the landing stopped. The lock file does not show"+
			" that the task must change, so do not sync the task. Confirm that no git process still uses the lock file, and"+
			" remove the lock file when it stays without one.",
		f.lock,
		span(lockWait.Seconds()),
	)
	if f.unrestored {
		text += fmt.Sprintf(
			" The landing did not restore the main checkout %s, so repair it before the next landing. Run the git command"+
				" that the error names again there, and run git clean -fd there.",
			f.repo,
		)
	}

	return text + " Then land again."
}

// lowMemory returns the action for a landing that found no memory for its
// next step.
func (f *facts) lowMemory() string {
	text := fmt.Sprintf(
		"The memory that the commands of every session share remained short for %s, so the landing stopped before its next"+
			" step. The shortage does not show that the task must change. Act on it as %s says for %s, and land again.%s",
		span(memoryWait.Seconds()),
		f.reference("landing.md"),
		f.code,
		dontSync,
	)
	if f.n > 1 {
		text += f.counted()
	}

	return text
}

// unhealthy returns the action for a failed health command.
func (f *facts) unhealthy() string {
	const repair = " Repair the service and land again." + dontSync

	switch {
	case f.step == "":
		return "The health command failed before the merge, so a service that the check or a commit hook requires is down." +
			repair

	case f.n == 1:
		return fmt.Sprintf(
			"The health command failed after the %s failed, so a service stopped during the %s.%s",
			f.step,
			f.step,
			repair,
		)

	default:
		return fmt.Sprintf(
			"The health command failed after a failed step of this task %d times. Do not land the task again. Read %s. When the"+
				" log shows that the change causes the failure, such as with a test that stops the service, sync the task with"+
				" that log as the reason: %s. Otherwise note the task: %s.",
			f.n,
			f.log,
			f.syncCommand(),
			f.noteCommand(),
		)
	}
}

// noWorktree returns the action for a missing worktree.
func (f *facts) noWorktree() string {
	if f.commit != "" {
		return fmt.Sprintf(
			"An earlier landing recorded the commit %s of the task on %s, removed the worktree, and then stopped. The task has"+
				" landed. Run %s, which sets the aven task to done.",
			f.commit,
			f.base,
			f.command("set", stateLanded),
		)
	}

	lost := fmt.Sprintf(
		"The worktree of the task went missing after its review, and the run records no commit of the task on %s. Run git"+
			" worktree prune in the clone %s.",
		f.base,
		f.clone,
	)

	switch {
	case f.hasBranch:
		return fmt.Sprintf(
			"%s Then run %s there, record the repair in notes.md, and land the task again.",
			lost, proc.Join("git", worktreeArg, addArg, f.worktree, f.branch),
		)

	case f.resumes:
		// Another repository of the task holds a commit of the task, so the
		// relaunch resumes at a review round, as args says. The sync agent
		// makes the change in the new branch.
		reason := fmt.Sprintf(
			"The landing found neither the worktree %s nor the branch %s of the task. Make the change of the task in that"+
				" worktree again.",
			f.worktree,
			f.branch,
		)

		return fmt.Sprintf(
			"%s The branch %s is gone as well, so the change of the task there is lost. Another repository of the task holds a"+
				" commit of the task, so a plain relaunch resumes at a review round. Sync the task with %s The relaunch cuts a"+
				" new branch %s from %s there. Land the task after its launch ends approved or landable.",
			lost,
			f.branch,
			f.command("args", "--sync "+proc.Quote(reason)),
			f.branch,
			f.base,
		)

	default:
		return fmt.Sprintf(
			"%s The branch %s is gone as well, so relaunch the task with %s. The relaunch starts from %s at the implementer."+
				" Land the task after its launch ends approved or landable.",
			lost,
			f.branch,
			f.command("args", ""),
			f.base,
		)
	}
}

// otherEmpty returns the action of a landing whose branch in another
// repository lost its change.
//
// An earlier landing proposed the task in that repository. The branch there
// holds no change against its base branch when its pull request merged
// before the run recorded the merge, or when a fix reverted the change
// there. Either way the repository of the run can still hold a change of
// the task, so the task neither lands nor closes here. The merged command
// records that the base branch there holds the change, and the next landing
// proposes the rest of the task.
func (f *facts) otherEmpty() string {
	read := fmt.Sprintf(
		"The task records no pull request there. When the remote holds an open pull request of %s, close it.", f.branch,
	)
	if f.url != "" {
		read = fmt.Sprintf(
			"Read the state of the pull request %s of the task there with %s, and close it when it is open.",
			f.url,
			readPull,
		)
	}

	return fmt.Sprintf(
		"An earlier landing proposed the task in %s, and its branch there now holds no change against %s. So the pull request"+
			" there merged, or the task no longer changes %s. %s When it merged, bring the merge into %s in the main checkout"+
			" %s. Then run %s, which records that %s holds the change of the task there and keeps the task approved, and land"+
			" the task again. Do not sync the task, and do not set it to landed or closed.",
		f.name,
		f.base,
		f.name,
		read,
		f.base,
		f.repo,
		f.command("merged", "--repo "+f.name),
		f.base,
	)
}

// empty returns the action for a task that holds no change.
func (f *facts) empty() string {
	landed := f.command("set", stateLanded)

	// A relaunch of a proposed task can end in EMPTY while its pull request
	// is still open, or after its pull request merged.
	shut := ""
	if f.url != "" {
		shut = fmt.Sprintf(" Close the pull request %s first when it is open.", f.url)
	}

	switch {
	case f.name != "":
		return f.otherEmpty()
	case f.commit != "":
		return fmt.Sprintf(
			"An earlier landing of the task recorded the commit %s on %s, and then it stopped before it removed the worktree."+
				" The task has landed. Run %s, which sets the aven task to done and removes the worktree and the branch.%s",
			f.commit,
			f.base,
			landed,
			dontSync,
		)

	case len(f.merged) > 0:
		// The pull requests of the task in other repositories merged, so the
		// change of the task landed there.
		noun := "pull request"
		if len(f.merged) > 1 {
			noun += "s"
		}

		return fmt.Sprintf(
			"The task holds no change in %s, and its %s in %s merged. So the change of the task has landed.%s Run %s, which"+
				" sets the aven task to done and removes the worktree and the branch.%s",
			f.repo,
			noun,
			strings.Join(f.merged, " and "),
			shut,
			landed,
			dontSync,
		)

	case f.own:
		return f.madeElsewhere(landed, shut)
	default:
		return f.noChange(shut)
	}
}

// closeCommand returns the command that closes the task.
func (f *facts) closeCommand() string {
	return f.command("set", stateClosed+" --note '<evidence>'")
}

// madeElsewhere returns the action for a task whose change a commit of the
// base branch made. landed is the command that lands the task, and shut is
// the step that closes its pull request.
func (f *facts) madeElsewhere(landed, shut string) string {
	found := fmt.Sprintf(
		"A commit of %s made the change of the task. Find that commit, such as with %s -- <file> for a file of the task."+
			" When the commit comes from this task",
		f.base,
		proc.Join("git", "log", "--oneline", f.base),
	)

	// The pull request of the repository of the run made the change only
	// there.
	merge := f.url != ""

	if f.all {
		texts := make([]string, 0, len(f.owners))

		for _, owner := range f.owners {
			texts = append(texts, fmt.Sprintf(
				"A commit of %s in the main checkout %s made the change of the task there. Find that commit, such as with %s --"+
					" <file> for a file of the task there.",
				owner.base,
				owner.checkout,
				proc.Join("git", "-C", owner.checkout, "log", "--oneline", owner.base),
			))
		}

		found = strings.Join(texts, " ") + " When the commit comes from this task"
		if len(f.owners) != 1 {
			found = strings.Join(texts, " ") + " When each commit comes from this task"
		}

		merge = merge && slices.ContainsFunc(f.owners, func(o checkoutBase) bool { return o.checkout == f.repo })
	}

	read := ""
	if merge {
		read = fmt.Sprintf(
			" The merge of the pull request %s of the task is such a commit, so read the state of that pull request with %s.",
			f.url,
			readPull,
		)
	}

	return fmt.Sprintf(
		"%s, the task has landed, so run %s.%s When another commit made the change, such as the commit of a task that covers"+
			" this task, close the task: %s.%s%s",
		found,
		landed,
		read,
		f.closeCommand(),
		shut,
		dontSync,
	)
}

// noChange returns the action for a task whose branches hold no change of
// their own. shut is the step that closes its pull request.
func (f *facts) noChange(shut string) string {
	whose := f.branch + " holds no change of its own"
	if f.all {
		whose = "The branches of the task hold no change of their own"
	}

	text := fmt.Sprintf(
		"%s. Read the summary and the notes of the last result of the task. When they say that the task does not need a"+
			" change, close the task: %s.%s",
		whose,
		f.closeCommand(),
		shut,
	)

	if f.n > 1 {
		return fmt.Sprintf(
			"%s Otherwise note the task, which has ended in EMPTY %d times: %s.%s",
			text,
			f.n,
			f.noteCommand(),
			dontSync,
		)
	}

	// The args command starts a task at the implementer only when no branch
	// of the task holds a commit that its base branch lacks. A branch whose
	// commits cancel each other out still holds such commits, so the
	// relaunch then resumes at a review of an empty diff. A task of several
	// repositories resets each branch that holds such commits.
	resets := f.resets
	if !f.all {
		resets = []checkoutBase{{f.worktree, f.base}}
	}

	steps := make([]string, 0, len(resets))
	for _, reset := range resets {
		steps = append(steps, proc.Join("git", "-C", reset.checkout, "reset", "-q", "--hard", reset.base))
	}

	text += " Otherwise"
	if len(steps) > 0 {
		text += " run " + strings.Join(steps, " and ") + ", and"
	}

	text += fmt.Sprintf(" relaunch the task with %s.", f.command("args", ""))

	// A reset of the worktree in the repository of the run rewrites the
	// branch of its pull request, so the next push replaces the branch on
	// the remote.
	if f.url != "" && slices.ContainsFunc(resets, func(r checkoutBase) bool { return r.checkout == f.worktree }) {
		text += " The remote holds the branch of that pull request, so set force_with_lease on the next push."
	}

	return text + dontSync
}

// badCheckout returns the action for a main checkout that an agent or a
// hook changed.
func (f *facts) badCheckout() string {
	return fmt.Sprintf(
		"An agent or a hook changed the main checkout %s. Stop landing, find the cause, and repair the checkout before the"+
			" next landing.",
		f.repo,
	)
}

// dirty returns the action for a main checkout that holds uncommitted
// changes.
//
// An earlier landing can have left a squash, and it can be a landing of
// another task. Nothing else reports that such a landing did not finish. So
// the action names the branch of that squash and the command that discards
// the squash. When the squash belongs to another task, the action also says
// to land that task again.
func (f *facts) dirty() string {
	if f.squash == "" {
		return f.badCheckout()
	}

	branch := strings.TrimPrefix(f.squash, squashRefs)
	discard := proc.Join("git", "-C", f.repo, "reset", "-q", "--hard") + " && " +
		proc.Join("git", "-C", f.repo, "update-ref", "-d", f.squash)

	land := "land again in a background Bash call."
	if branch != f.branch {
		land += fmt.Sprintf(" The landing of the task of %s did not finish, so land that task again too.", branch)
	}

	text := fmt.Sprintf(
		"An earlier landing stopped during its squash of %s, such as when the shell of a foreground Bash call that started it"+
			" with & exited. That landing left the change of %s staged in the main checkout %s.",
		branch,
		branch,
		f.repo,
	)

	if !f.more {
		return fmt.Sprintf(
			"%s The main checkout holds no other change. Discard the squash with %s, and %s", text, discard, land,
		)
	}

	return fmt.Sprintf(
		"%s The main checkout also holds changes that the squash did not stage, such as a file that a commit hook wrote"+
			" before the stop. Find the cause of each unstaged change and each untracked file in the output, and repair the"+
			" checkout. Then discard the squash and each unstaged change of a tracked file with %s, and %s",
		text,
		discard,
		land,
	)
}
