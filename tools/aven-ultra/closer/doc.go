// Package closer holds the commands of the aven-ultraclose skill, which
// closes the open aven tasks of a repository with agents and lands each
// finished task.
//
// The caller is the orchestrator of the skill, a Claude Code session. It
// runs every command from inside the repository, and [Run] finds the run of
// that repository.
//
// # Run Directory
//
// The run directory holds state.json, rules.md, notes.md, the logs of the
// landings, and one directory per task. The records of tools/aven-ultra/runs
// name it, so a later session of the host continues the run. Another host
// that mounts the same repository keeps a record of its own.
//
// The directory of a task holds its task file, its commit message, its
// review history, the files of its launches, and the summary and the notes
// of its change. It also records that this run started the task. A command
// that settles a task as landed or closed deletes the scratch directory of
// the task.
//
// # Sessions
//
// The state of a run records its session and the version of the skill, which
// is a hash of SKILL.md and of each reference file. A session continues each
// run that has an unfinished task, except a run that comes from another
// session and from another version of the skill. The orchestrator wrote the
// config, the rules.md, and the notes.md of that run as the text of that
// version says. The init command starts a new run in its place, and it moves
// the unfinished tasks and the noted tasks into the new run. Each task keeps
// its state, its directory, its branch, and its worktree.
//
// Init moves the tasks only to a run with the same base branch whose
// landings end the same way. It leaves in the earlier run each pending task
// that no agent started and that the queue filters of the new run leave out,
// unless a moved task waits for it.
//
// A home-manager switch can replace the skill during a run. The state holds
// the version that each session loaded, and each ACTION line then tells the
// session to read SKILL.md again.
//
// # Queue
//
// The queue of a run holds the open tasks of aven that are not an epic and
// that pass the queue filters. The filters narrow the queue by status, by
// priority, by label, and by epic. The triage command loads tasks into the
// run. The next command starts one task per free slot. A task that depends
// on another task starts after that task settled. A task marked last starts
// after every other task, and no other task starts before its work ends, not
// even a task that joins the run later. Two running tasks can edit the same
// file. The caller resolves an easy conflict between them at the landing.
//
// Without a status flag, init leaves out the backlog. The file command creates
// each task as backlog, so a run does not take the tasks that it files. The
// user moves such a task to inbox or todo for a later run.
//
// The next command waits only for tasks of the run. So the triage command
// refuses a task when the filters keep one of its open blockers from the
// run. It also refuses tasks that wait for each other, because none of them
// can start. Such a cycle can still form without a triage, such as when init
// adds the dependencies that aven recorded after the triage. The status
// command then names the tasks of the cycle.
//
// # Launches
//
// Each task runs in launches of package launch. [closeTask] decides which
// agent comes next, and the templates in the prompts directory give the
// assignments. The agents of a launch run one after another:
//
//   - One implementer. A task whose branch does not land gets a sync agent
//     instead, which merges the base branch and repairs the change.
//   - One reviewer per round, which reads the change without an earlier
//     context.
//   - One fixer per round, which answers each finding and merges the base
//     branch.
//   - A last cycle, after a round of minor findings or at the cap of the
//     rounds. Its fixer applies only exact fixes, and one bounded review
//     follows. When minor findings remain, an agent narrows the claims of
//     the change to what holds, and each remaining finding becomes a
//     follow-up task.
//
// A task whose findings remain open after the last cycle ends unconverged.
// When its last reviewer tested the fix of an open finding, the result asks
// for a relaunch with a sync agent, which gets the open findings. The state
// counts these relaunches, and their cap ends the work on a task that does
// not converge.
//
// An assignment never states the cap of the rounds, and it never says that a
// cycle is the last one. Agents that know the cap rush or soften their work
// near it.
//
// An agent that returned no valid result gets one retry. A usage limit and
// an expired login stop every agent, so an agent that one of them stops does
// not count. The state records the cause, and the launch waits for the same
// agent. No command starts an agent until the next command gets --usage-reset
// or --signed-in.
//
// # Work Clones
//
// A sandboxed command cannot write the worktree records of a main checkout.
// So the tasks work in a bare clone of each repository, the work clone, which
// lies beside the run records. The task branches, the task worktrees, and
// the kept branches live there, and every run of the host shares them. Each
// command that reads its branches first sets its base branch to the base
// branch of the main checkout.
//
// A run resumes only the branches and the worktrees that it created. When an
// earlier run left work for a pending task, the next command waits with every
// task until the leftover command moved that work out of the way. That
// command keeps each commit and each uncommitted change.
//
// # Landings
//
// The land command takes one task, and landings wait for one lock. A landing
// merges the base branch into the worktree, runs the check of the project,
// and then ends in one of two ways, as the target of the run says:
//
//   - It squashes the task into one commit on the base branch, in the main
//     checkout and with the commit hooks. The result is OK.
//   - It renames the task branch for a pull request and sets the task to
//     proposed. The result is PR. The program does not contact a remote, so
//     the caller pushes the branch and opens the pull request, and the
//     opened command records it. The merged command lands the task after the
//     base branch holds the merge.
//
// The target pr also lets a task change other repositories of the repos
// directory. The landing then proposes one pull request per repository, and
// the pull request of the repository of the run merges last, because its
// change can depend on the others.
//
// A landing that fails leaves its task approved and the main checkout as it
// found it. The result POSTDIRTY is the exception, because the base branch
// holds the commit by then.
//
// The args command can relaunch a task during its landing. The landing then
// stops with an error before it commits or proposes the task, because no
// review covers the commits of the new launch. After the landing starts to
// commit or propose the task, the args and set commands refuse the task until
// the landing ends.
//
// The commands of other sessions can fill the memory that every command on
// the host shares. So a landing waits before the merge, and again before the
// commit, until the slice of the commands has enough free memory. It prints
// a WAIT line first. When the memory remains short, the result is LOWMEMORY.
//
// The base branch can gain commits during the check or a wait. When it did, a
// landing that squashes the task merges the base branch and runs the check
// again before the commit.
//
// A landing waits a moment for the lock file of git that another process
// holds. It stops a step that runs longer than the step timeout, and with it
// every process of the process group of that step. It does the same when a
// signal ends the land command during a step. SIGTERM and SIGHUP between two
// steps end the command at once, but the git command that restores the main
// checkout still finishes its work.
//
// After the commit, a landing removes the worktree, deletes the branch, and
// closes the aven task. One of these commands can fail, such as aven with a
// locked database. The task still lands, and the output holds the command
// that the caller runs again. In the same way, the file command records each
// aven task at once, so a second call after an error finishes that task and
// does not create another one.
//
// # Actions
//
// The status, triage, next, step, opened, and land commands print an ACTION
// line, and so does a merged command that lands its task. The line names what
// the caller does next, with each path quoted for a shell. When only the
// failing output shows a cause, the line names the file of the references
// directory that holds the procedure. The next command prints its line to
// stderr, because its stdout holds only the list of agents.
//
// # Disks
//
// The build caches of the agents can fill a disk. The watch command exits
// with a DISK line when the free space of a watched file system falls below
// its floor, and with an ENDED line when the run ends.
package closer
