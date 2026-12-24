# Setup

Do these steps when the `ACTION` line of `ultraclose.py status` sends you
here, or when `status` fails with `no run found`. New runs do not take the
config, the `rules.md`, or the `notes.md` of an earlier run, because their
values fit the tasks of that run. When this session already created an
empty run, do the same steps with `ultraclose.py config` in place of `init`
in step 3.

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
3. Run `ultraclose.py init --run <scratchpad>/ultraclose --limit <N>` with
   the flags that the Flags section names. Before you replace a run with
   unfinished tasks, stop each Workflow that still runs one of them.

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
  | `not the backlog` | `--skip-status backlog` |
  | `medium priority and up` | `--min-priority medium` |
  | `the bug and docs tasks` | `--label bug --label docs` |
  | `everything except self-improve` | `--skip-label self-improve` |
  | `APP-7KQ9`, the ref of an epic | `--epic APP-7KQ9` |
  | `everything except the epic APP-7KQ9` | `--skip-epic APP-7KQ9` |

  When the arguments describe an epic without its ref, find the ref with
  `aven list --epics --open --project <key>`. A run with `--epic` also takes
  each task that someone adds to the epic during the run.

- **Models:** pass `--model <role>=<model>` for each role that the
  arguments name, with the id of the model, such as `claude-opus-5-5` for
  `opus-5-5`. Pass the `default` role for a model that the arguments give
  to every other agent. So `fable-5-2 for the implementer and opus-5-5
  elsewhere` becomes
  `--model implementer=claude-fable-5-2 --model default=claude-opus-5-5`.
- **`--check '<command>'`:** the full check of the project, unless the
  commit hook already runs it. Always pass it for a `pr` target.
- **`--health '<command>'`:** a fast command that fails when a service of
  the check or a hook is down, such as `docker version`.
- **`--step-timeout <seconds>`:** at least twice the longest time that a
  healthy check or commit takes. The default is 3600 seconds.
- **`--shared <glob>`:** each kind of file that two running tasks may both
  edit. The default globs cover test files.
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

When the base branch does not follow a remote branch, `init` prints that it did
not compare the two. Then confirm that the remote holds each commit of the
local base branch.

`init` prints each task that it takes from an earlier run after a `moved`
line, and each task that it leaves there after a `left` line. Record both
kinds in `notes.md` when a line gives a filter or a pull request as the
reason. Start each moved inflight task again as `resume.md` says. A moved
task with a `waits for` reason starts before its blocker lands. So set it
to noted, or widen the filters with `config`, before you run `next`.

## Rules

Every agent reads `rules.md`, so state each rule as an instruction:

- The commands that build, test, and run the full check.
- The commit message format, taken from the log and the hook config.
- Whether breaking changes are free, and which callers a change must
  update.
- The skills to load before an agent writes prose.
- Commands that agents must not run. A `dagger call` from a linked
  worktree has emptied the index of the main checkout, so forbid Dagger
  in worktrees unless the project requires it.
- A section for each other repository of the run, named after it, with
  the rules of this list for that repository.
- A private lint cache for each worktree, when the project lints with
  golangci-lint. With the cache that all checkouts share, golangci-lint
  2.12 reports the issues of a worktree that a landing removed. Tell agents
  to set
  `GOLANGCI_LINT_CACHE="$(git rev-parse --absolute-git-dir)/golangci-lint-cache"`
  for each command that runs golangci-lint, such as `task lint`.

Do not write these rules, because the Workflow prompts hold them:

- **Where to report a fault outside the task:** the prompts ask for it in
  `defects`. Agents put `rules.md` above their defaults, so a rule that
  sends the fault to `notes` hides it in prose.
- **How to commit:** the prompts send each agent to the skills of its
  session that cover committing. They also forbid commit hooks, pushes,
  pull requests, and task refs in messages.
- **The review cap:** agents must not learn it.

## Memory

All agents of the run share the memory and the CPUs of one machine. The
Workflow prompts allow each agent at most two build, test, or probe
commands at the same time. So a run with a limit of 5 can run 10 of them,
and the check and the hooks of a landing run beside them. Each task that
you relaunch after a failed landing adds one agent beyond the limit.

When the memory cannot hold that number of copies of the heaviest test or
build, allow fewer commands in `rules.md`, such as one race test at a time
in each agent. When the memory cannot hold a landing and one copy for each
task that the limit allows, lower the limit with
`ultraclose.py config --limit <N>`, even when the arguments set it. Tell
the user the limit and the reason, and record both in `notes.md`.

## Triage

List the queue with `ultraclose.py untriaged --project <key>`. The command
applies the filters of the run. Add each other `aven list` filter that the
arguments hold, such as `--has-metadata review`, to every call.

`--project` takes the key of a project, not the prefix of its refs. The
`Project:` line of the session-start aven context gives the key.
`aven project list` prints one line per project, with the key first and
the prefix after it.

For each task, predict the files that it edits. Let Explore agents
read the code in parallel, and write the result as a JSON list:

```json
[{"ref": "APP-7KQ9", "title": "...", "priority": "high",
  "files": ["pkg/a.go"], "after": ["APP-7KQ0"], "last": false}]
```

Load the list with `ultraclose.py triage <file>`, now and for each later
task:

- **`after`:** the tasks that must land first. `triage` adds each open
  dependency that aven records, so write only the order that aven does not
  record. After the aven dependencies of a pending task change, load the
  task again.
- **`last`:** true for a task that changes the commit hooks, the check, or
  the pins between the modules of the repository. Every such task runs
  alone after the other tasks.
- **`repos`:** the files of each other repository that the task changes,
  as `repositories.md` says.

When `triage` refuses a task because of the filters, its message says
whether to remove the row, to set the task to noted, or to widen the
filters. Record each such task in `notes.md`. `untriaged` still lists it.

With `--epic`, `triage` also refuses each child that waits for an open task
outside the named epics. Do not add the epic of that blocker to the filters
on your own, because the run then closes every child of that epic. Tell the
user which child waits for which task.

When `triage` warns about a `--shared` glob that does not match any file, replace a
misspelled glob with
`ultraclose.py config --unshared <old> --shared <new>`. Keep a glob that
covers a file of a task that you have not triaged yet.

## Config changes

`ultraclose.py config` changes the config of the run, and `config --help`
lists its flags. A change applies to the commands that start after it, so a
running Workflow and a queued landing keep their values. The target is
fixed, because each task starts from its base branch.

The filter flags of one dimension replace every filter of that dimension.
The filters also apply to each task that the run files, and the run keeps
each task that it holds.

When you pass a `default` model to a run that names models, also pass
`--model <role>=` for each role that must run on the new default.
