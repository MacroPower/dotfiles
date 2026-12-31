# Setup

Do these steps when the `ACTION` line of `aven-ultra close status` sends you
here, or when `status` fails with `no run found`. New runs do not take the
config, the `rules.md`, or the `notes.md` of an earlier run, because their
values fit the tasks of that run. When this session already created an empty
run, do the same steps with `aven-ultra close config` in place of `init` in
step 3.

## Steps

1. Choose the target from the arguments:

   | Arguments | Flag |
   | --- | --- |
   | No target, and the default branch is `main` | Leave the flag out |
   | No target, and the default branch has another name | `--target <default branch>` |
   | A branch | `--target <branch>` |
   | Pull requests against `main` | `--target pr` |
   | Pull requests against another branch, or a default branch with another name | `--target pr:<branch>` |

   A landing on a branch target commits in the main checkout, where the
   commit hooks run. A landing with a `pr` target ends with a branch that
   you push and propose as a draft pull request, and the commit
   hooks do not run.
2. Find how the project builds, tests, and checks itself, and what its
   commit hooks run. Read CLAUDE.md, the task runner config, and
   `git log -15`. Find the build caches that those commands fill, and the
   file system that holds each cache. Some caches evict their content when
   the free space of the disk falls to a threshold, so find that threshold
   for each cache. Do the same for each other repository that a task of the
   queue changes.

   All worktrees share one golangci-lint cache. With a shared cache,
   golangci-lint versions before 2.13.2 report issues under the path of
   another worktree. When any repository of the run pins such a version,
   upgrade the pin to 2.13.2 or later. The base branch of that repository
   must hold the upgrade before step 3. With 2.13.2 or later, never give a
   worktree a lint cache of its own, because each new worktree then lints
   everything again.

   Check that a second worktree reuses the builds of the first one, as the
   Build caches section says.
3. Run `aven-ultra close init --run <scratchpad>/ultraclose --limit <N>`
   with the flags that the Flags section names. Before you replace a run
   with unfinished tasks, stop each agent that still works on one of them.

   Act on the output of `init` as the Init output section says.
4. Write `rules.md` in the run directory, as the Rules section says.
5. Compare the memory of the machine with the agents, as the Memory section
   says.
6. Triage the queue, as the Triage section says.

## Flags

`init --help` describes each flag. Set these from the arguments and from
what step 2 found:

- **Filters:** pass one flag for each value that the arguments name:

  | Arguments | Flags |
  | --- | --- |
  | `only todo and inbox` | `--status todo --status inbox` |
  | No status | Leave the status flags out, and `init` skips the backlog |
  | `also the backlog` | `--status inbox --status backlog --status todo --status active` |
  | `medium priority and up` | `--min-priority medium` |
  | `the bug and docs tasks` | `--label bug --label docs` |
  | `everything except self-improve` | `--skip-label self-improve` |
  | `APP-7KQ9`, the ref of an epic | `--epic APP-7KQ9` |
  | `everything except the epic APP-7KQ9` | `--skip-epic APP-7KQ9` |

  When the arguments describe an epic without its ref, find the ref with
  `aven list --epics --open --project <key>`. A run with `--epic` also takes
  each task that someone else adds to the epic during the run.

  Each status flag replaces the default, so pass `--skip-status backlog`
  beside every other `--skip-status`.

  The run files its own tasks as `backlog`. So when the arguments ask for
  the backlog, run `aven-ultra close config --skip-status backlog` after the
  first triage. The run keeps each task that it holds, and it does not take
  the tasks that it files.

- **Models:** pass `--model <role>=<model>` for each role that the
  arguments name. The model is `fable`, `haiku`, `opus`, or `sonnet`,
  because the Agent tool does not take a model id. When the arguments name a
  version, such as `opus-5-5`, tell the user that the run uses the version
  that the alias selects. Pass the `default` role for a model that the
  arguments give to every other agent. So `fable for the implementer and
  opus elsewhere` becomes
  `--model implementer=fable --model default=opus`.
- **`--check '<command>'`:** the full check of the project, unless the
  commit hook already runs it. Always pass it for a `pr` target.
- **`--health '<command>'`:** a fast command that fails when a service of
  the check or a hook is down, such as `docker version`.
- **`--step-timeout <seconds>`:** at least twice the longest time that a
  healthy check or commit takes. The default is 3600 seconds.
- **`--memory-floor-percent <N>`:** the share of the memory that a landing
  waits for, as the Memory section says. The default is 40.
- **`--disk-path <path>`:** each build cache on another file system than
  the repository and your home directory, such as the data directory of
  Docker.
- **`--disk-floor-percent <dir>=<N>`:** each cache with a threshold in
  percent of the disk. Set N to more than that threshold. For example, the
  default garbage collection of the Dagger engine prunes its cache until
  20% of the disk is free. So pass 25 with a directory on the file system
  that holds the state of the engine. A landing with an evicted cache takes
  many times as long.
- **`--disk-floor-gb <N>`:** more than the default of 30 when a cache has a
  higher threshold in GB.
- **`--repo` and `--repo-check`:** each other repository that a task of the
  queue changes, as `repositories.md` says.

Pass `--force` only when the user asks for an empty run, or to change the
target of an empty run. It leaves the unfinished tasks of the
earlier run behind as leftover work.

## Init output

When `init` fails, its error names the cause. These causes need a decision
of the user:

- **The main checkout has another branch checked out:** when the arguments
  name the target branch, check it out with `git switch <branch>`.
  Otherwise ask the user where the tasks land.
- **The main checkout holds uncommitted changes:** ask the user before you
  commit or remove a change that this session did not make.
- **The base branch holds a commit that its upstream branch lacks:** each
  pull request then carries that commit. Ask the user whether to push the
  base branch.
- **The unfinished tasks of the earlier run have another target:** ask the
  user whether the new run keeps that target, or starts without those tasks
  with `--force`.
- **The earlier run holds another repository at another path:** ask the user
  whether to restore that path, or to start without those tasks with
  `--force`.

When the base branch does not follow a remote branch, `init` prints that it did
not compare the two. Then confirm that the remote holds each commit of the
local base branch.

`init` prints each task that it takes from an earlier run after a `moved`
line, and each task that it leaves there after a `left` line. Record both
kinds in `notes.md` when a line gives a filter or a pull request as the
reason. Start each moved inflight task again as `resume.md` says. A moved
task with a `waits for` reason starts before its blocker lands. So set it
to noted, or widen the filters with `config`, before you run `next`.

## Build caches

Each task gets a new worktree, so a cache that depends on the path of the
worktree starts empty for each task. The agents then wait for builds
instead of working. Some tools have a flag that leaves the path out of the
cache key. For Go, that flag is `-trimpath`. Without it, each new worktree
compiles every package of the project and runs every test again.

Test the flag before you use it. Add two throwaway worktrees of the base
branch, run the tests with `GOFLAGS=-trimpath` in the first one, and run
them again in the second one. The second run must print `(cached)`. A test
that finds its files through `runtime.Caller` fails with the flag, and so
does a test whose dependency does.

- When every test passes, write the flag into each command of `rules.md`,
  and pass a `--check` command that sets it too. The landing then reuses
  the results of the agents.
- When some packages fail, name them in `rules.md`. Agents test those
  packages without the flag and every other package with it. Leave the
  flag out of the `--check` command.

## Rules

Every agent reads `rules.md`, so state each rule as an instruction:

- The commands that build, test, and run the full check. Give one test
  command with its exact flags, because a run with other flags, such as
  one without `-race`, does not reuse the cache of the first.
- The commit message format, taken from the log and the hook config.
- Whether breaking changes are free, and which callers a change must
  update.
- The skills to load before an agent writes prose.
- Commands that agents must not run. A `dagger call` from a linked
  worktree has emptied the index of the main checkout, so forbid Dagger
  in worktrees unless the project requires it.
- A section for each other repository of the run, named after it, with
  the rules of this list for that repository.

Do not write these rules, because the assignments of the agents hold them:

- **Where to report a fault outside the task:** the assignments ask for it in
  `defects`. Agents put `rules.md` above their defaults, so a rule that
  sends the fault to `notes` hides it in prose.
- **How to commit:** the assignments send each agent to the skills of its
  session that cover committing. They also forbid commit hooks, pushes,
  pull requests, and task refs in messages.
- **The review cap and the cap on the relaunches:** agents must not learn
  either cap.
- **Cached results:** the assignments tell each agent to trust them. Never
  write a rule that asks for a fresh run, such as with `-count=1`.

## Memory

All agents of the run share the memory and the CPUs of one machine. The
assignments allow each agent at most two build, test, or probe
commands at the same time, and the commands of the agents that it starts
count toward these two. So a run with a limit of 5 can run 10 of them,
and the check and the hooks of a landing run beside them. Each task that
you relaunch after a failed landing adds one agent beyond the limit.

When the memory cannot hold that number of copies of the heaviest test or
build, allow fewer commands in `rules.md`, such as one race test at a time
in each agent. When the memory cannot hold a landing and one copy for each
task that the limit allows, lower the limit with
`aven-ultra close config --limit <N>`, even when the arguments set it. Tell
the user the limit and the reason, and record both in `notes.md`.

The commands of other sessions can share that memory too. On a Linux host
that puts all Claude Code commands into one systemd slice with a memory
limit, a landing waits until 40% of the limit is free. `landing.md` says
what to do when the memory remains short. Compare that share with the
memory that the check and the hooks of a landing hold. When they hold more,
set a higher share with `--memory-floor-percent <N>`. When a landing
requires less memory, a lower share makes it wait less often.

## Triage

List the queue with `aven-ultra close untriaged --project <key>`. The
command applies the filters of the run. Add each other `aven list` filter
that the arguments hold, such as `--has-metadata review`, to every call.

`--project` takes the key of a project, not the prefix of its refs. The
`Project:` line of the session-start aven context gives the key.
`aven project list` prints one line per project, with the key first and
the prefix after it.

For each task, predict the files that it edits, and find the tasks that it
depends on. Let Explore agents read the code in parallel, and write the
result as a JSON list:

```json
[{"ref": "APP-7KQ9", "title": "...", "priority": "high",
  "files": ["pkg/a.go"], "after": ["APP-7KQ0"], "last": false}]
```

Load the list with `aven-ultra close triage <file>`, now and for each later
task:

- **`files`:** the files that the task edits, relative to the repository.
  They do not make a task wait. Compare them with the files of the other
  rows, and with the `files` of each unfinished task in `state.json`, to
  find the tasks that might depend on each other.
- **`after`:** the tasks that must land first. Name another task only when
  this task builds on its result, or when both tasks redesign the same
  code. In the second case, choose which task lands first, and name it
  only in the row of the other task, because `triage` refuses tasks that
  wait for each other. Two tasks that edit different parts of one file run
  at the same time, because you resolve an easy conflict at the landing.
  `triage` adds each open dependency that aven records, so write only the
  order that aven does not record. After the aven dependencies of a
  pending task change, load the task again.
- **`last`:** true for a task that changes the commit hooks, the check, or
  the pins between the modules of the repository. Every such task runs
  alone after the other tasks. After it starts, no other task starts until
  it lands or you set it to closed, noted, or pending. A task that you
  triage in that time waits too. A task that comes after such a task must
  also have `last`, or `triage` refuses the list.
- **`repos`:** the files of each other repository that the task changes,
  as `repositories.md` says.

When `triage` refuses a task because of the filters, its message says
whether to remove the row, to set the task to noted, or to widen the
filters. Record each such task in `notes.md`. `untriaged` still lists it.

With `--epic`, `triage` also refuses each child that waits for an open task
outside the named epics. Do not add the epic of that blocker to the filters
on your own, because the run then closes every child of that epic. Tell the
user which child waits for which task.

## Config changes

`aven-ultra close config` changes the config of the run, and `config --help`
lists its flags. A change applies to the commands that start after it, so a
queued landing keeps its values. A model applies to each agent that starts
after the command. The target is fixed, because each task starts from its
base branch.

The filter flags of one dimension replace every filter of that dimension.
The run keeps each task that it holds. Do not let the backlog in after the
first triage, because the run then takes the tasks that it filed.

When you pass a `default` model to a run that names models, also pass
`--model <role>=` for each role that must run on the new default.

## Closed queue

When the user asks for no new tasks in the run, such as "complete only what
is open now", close the queue. The run then finishes the tasks that it
holds, and each task that someone adds later waits in aven for a later run:

1. Triage each task that `untriaged` lists, except the tasks that the user
   leaves out. Also leave out each task that waits for a task that you
   leave out, and tell the user. `triage` can accept such a task, and
   `next` then starts it before its blocker lands. The run keeps each task
   that it holds, so the filter of step 2 does not remove them.
2. Run `aven-ultra close config --status active`. New tasks start as
   `inbox`, `backlog`, or `todo`, so the filter leaves them out. Record the
   request of the user in `notes.md`.
3. Continue to file each defect and each follow-up.

After step 2, triage only the tasks that the user names, even when an
`ACTION` line tells you to triage each task that `untriaged` lists. Another
session set each other listed task to active, and that session works on it.

To add a task that the user names later, set it to active with
`aven edit <ref> --status active`, and triage it. The status filter lets that
task in, and the queue remains closed. Do not change the status filter. When
`triage` refuses the task because of another filter, remove that filter, such
as with `aven-ultra close config --any-label` or `--any-epic`. The status
filter still leaves out each new task.

Before you set the task to active, find its open blockers with
`aven context <ref>`, which marks them with `unresolved=yes` under
`depends_on`. When the run does not hold one of them, ask the user whether to
add that blocker in the same way. When the user declines, do not triage the
task until the blocker closes. `triage` accepts the task when the blocker is
active, and `next` then starts the task before the blocker lands.
