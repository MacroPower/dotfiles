---
name: aven-ultraclose
description: >-
  Close every open aven task in the current project, or in the epics that
  you name, with parallel worktree agents and adversarial review.
argument-hint: "[concurrency] [epics] [filters] [models] [target]"
disable-model-invocation: true
---

# Aven Ultraclose

**Arguments:** $ARGUMENTS

Close every open task in the project's aven queue. Each task gets its own
worktree, an implementer, and a loop of adversarial review and fixes. Each
finished task lands on the target of the run.

You are the orchestrator. You schedule tasks, land them, and keep the
records. Subagents write and review the code. Runs last for days, so keep
diffs and logs out of your context, and read one only when a landing
fails.

The arguments set these values:

| Argument | Example | Effect |
| --- | --- | --- |
| A number | `3` | How many tasks run at the same time. The default is 5. |
| A target | `on release/v1`, `as pull requests` | Where the tasks land. By default, each task lands as one commit on the default branch. |
| The ref of an epic | `APP-7KQ9`, `everything except APP-7KQ9` | The run closes only the children of the epic, or it leaves them out. |
| A status, a priority, or a label | `only bugs`, `medium priority and up` | Filters that narrow the queue. |
| A model for a role | `opus for the reviewers` | The agents of that role run on the model. |
| Another `aven list` filter | `--has-metadata review` | You pass it to each `untriaged` command. |

## Tools

Run the commands of `aven-ultra close` from inside the repository. The
program is on `PATH`. It keeps the run state, picks tasks, creates
worktrees, and lands tasks. It also decides which agent of a task comes
next, and it files the defects that agents report. `--help` lists its
commands, and `<command> --help` lists the flags of one.

The program prints what you do next, so act on its output. The commands
`status`, `triage`, `next`, `step`, `opened`, and `land` print an
`ACTION` line. `merged` prints one when it lands the task. Each command
that refuses its task names the command that removes the cause.

A home-manager switch can replace this skill during a run. Each `ACTION`
line then tells you to read `SKILL.md` again before you take its action,
and the text of that file replaces this text.

`${CLAUDE_SKILL_DIR}/references` holds one procedure per file. Read a file
when its case arises, or when an `ACTION` line names it. After a
compaction, read it again before you continue its procedure:

| File | Read it |
| --- | --- |
| `setup.md` | Before you start a run, change its config, or triage a task |
| `resume.md` | When you continue a run in a new session, when a usage limit or an expired login stops an agent, or when the Agent tool refuses one |
| `landing.md` | When a landing fails, is slow, or leaves a failed command |
| `pull-requests.md` | When a landing ends with `PR`, and when a pull request merges, closes, or has a conflict |
| `repositories.md` | When a task changes another repository |
| `report.md` | When the run ends or the user stops it |

The run directory holds everything that must outlive your context:
`state.json`, `rules.md`, `notes.md`, `logs/`, and `tasks/<ref>/`. The
directory of a task holds its task file, its commit message (`msg.txt`),
its review history, the summary and the notes of its change, the files of
its agents, and their scratch files (`scratch/`). The program deletes
`scratch/` when the task lands or closes. Do not create or remove a task
directory yourself, because the program reads the directory as the record
that this run started the task.

## Start

Run `aven-ultra close status`, and take the action of its `ACTION` line.
The program decides whether this session continues the run of the repository.
When `status` fails with `no run found`, or because the run belongs to
another host, start a run as `setup.md` says.

## Loop

The queue is every open task that is not an epic and that passes the
filters of the run. By default, they leave out the backlog. The run files
its defects and follow-ups as `backlog`, and never works on them. Other
tasks that someone files join the queue. Repeat until the run ends:

1. Run `aven-ultra close next`. It starts one task per free slot, and it
   prints one object per started task, which describes the first agent of
   the task. Two running tasks can edit the same file, because only the
   `after` and `last` fields of the triage rows make a task wait.

   A landing with the result `OK` or `PR` runs `next` itself. In a turn
   that acts on such a landing, run this step only after one of these
   actions, because each of them can let a task start:
   - A triage that adds tasks, a config change, or a landing that you
     start.
   - The commands `leftover` and `merged`.
   - The commands `set <ref> noted`, `set <ref> closed`,
     `set <ref> landed`, and `set <ref> pending`.
2. Start one agent per object: call the Agent tool with exactly the
   fields of the object. The agent type is `aven-worker`. The prompt names
   the file that holds the assignment, so do not read that file, and do not
   add to the prompt.
3. Keep `aven-ultra close watch` running in a background Bash call. It exits
   with a `DISK` line when a watched file system is low, and with an `ENDED`
   line when the run ends. Start it again after you act on a `DISK` line,
   and after you add tasks to an ended run.
4. End the turn. Each agent that ends wakes you with a notification. Run
   `aven-ultra close step <ref> <output-file>` for it, whatever its status
   is. `<ref>` is in the description of the agent, and `<output-file>` is
   the path that the `<output-file>` tag of the notification names. `step`
   reads the result of the agent itself, so do not read the output file.
   Then take the action that its `ACTION` line gives.

   Agents also notify you while they wait for their own background
   commands. `step` then says that the agent has not ended, and it changes
   nothing. When it instead names agents that the agent started, run the
   command of the `ACTION` line after the notification of each of them.

   While the launch continues, `step` prints the object of the next agent.
   After the last agent, it prints the result of the launch. File the
   `defects` of a result in the same turn, as the Defects section says.

When `next` or a landing prints an empty list, triage the tasks that
`aven-ultra close untriaged --project <key>` lists, as `setup.md` says. Then
run `next` again when the triage added a task. When the `ACTION` line after
the list names a usage limit or an expired login, take that action instead.

When a usage limit or an expired login stops an agent, `step` records it,
and the task waits for the same agent. No agent starts again until you
check that the limit has reset, or until the user runs `/login`, as
`resume.md` says. `step` does not recognize every error text of an expired
login, and `resume.md` gives an example of a missed text.

These commands act on one task outside the loop:

- `aven-ultra close args <ref>` relaunches a task, and it prints the object
  of the first agent. It keeps the work in the worktree. `--sync '<reason>'`
  first merges the base branch and repairs what the reason names. The
  `ACTION` line of an `unconverged` result gives this command, with the
  reason, when the last reviewer tested a fix. `--final` sends a slow task
  to its last review cycle. When an agent of the task still runs, stop it
  with TaskStop before the relaunch.

  A relaunch also stops a landing of the task that has not started its
  commit or its proposal. After that point, `args` refuses the task until
  the landing ends, as the Refused landings section of `landing.md` says.
- `aven-ultra close set <ref> noted --note '<reason>'` ends the work on a
  task for this run, and it keeps the branch. It prints a `stuck` line for
  each pending task that waits for a noted task. Note those tasks too.
- `aven-ultra close set <ref> closed --note '<evidence>'` closes a task that
  does not need a change.
- `aven-ultra close set <ref> landed` closes a task whose change the base
  branch holds. Run it only when an `ACTION` line says so.

Keep every epic open while one of its children is open. Set an epic to
`done` when its last child lands. The `Miscellaneous` epic of the project
remains open, because it collects each later standalone task.

## Landing

Run `aven-ultra close land <ref> --next` in a background Bash call as soon
as a task is ready. Landings queue on a lock. The command merges the base
branch into the worktree, runs the check, and lands the task on the target
of the run. Then it runs `next`.

Each fixer also merges the base branch into its worktree, and the review
after the fixer covers that merge. So merge the base branch into a
worktree by hand only after a `CONFLICT` result. You then resolve each
easy conflict yourself, as `landing.md` says, and the task lands without
another review.

Start each landing with `run_in_background`, never with a trailing `&` in
a foreground Bash call. Some hosts stop each process of a foreground call
when its shell exits, and the landing then leaves its squash in the main
checkout.

Take the action that the `ACTION` line gives. After an `OK` or a `PR`
result, start the agents of the list that follows the `RESULT` line.
Skip each object whose task you relaunched after the landing started,
because an agent of that task runs already.

A failed landing leaves its task `approved`, unless its result is
`POSTDIRTY`. The run does not end while it holds an `approved` task. When
you fix something by hand before a landing, record the fix in `notes.md`,
because no reviewer saw it.

Do not report the time of a step with a `SLOW` line as normal. Find the
cause before you start another landing, as `landing.md` says.

## Defects

A defect is a fault that an agent found outside its task and left unfixed.
Every result lists its defects in `defects`, whatever its status. Each
entry holds a `title`, a `type`, and a `description`. Act on the status of
the result first, so that its landing or its relaunch runs in the
background while you file:

1. Search the skills that your session lists for each skill that covers
   filing a task. Load each skill that you find. Follow it for the project
   and the extra labels of each entry, and for each duplicate. When you do
   not find such a skill, every entry belongs to the project of `<ref>`,
   the task that reported it. Its type is then its only label.
2. Search the tasks of the project of each entry for a duplicate, because
   two results can report one defect in different words, and `file` does
   not compare them. When no skill says how to handle a duplicate, add the
   new evidence to the open task with `aven note`, and do not file the
   entry.
3. File the other entries with `aven-ultra close file <ref> <file> D1 D2`.
   `<file>` is the path in the `file` field of the result. `D1` is the first
   entry of `defects`.

   The command creates each task with its type as a label. It adds the
   task to the `Miscellaneous` epic, links it to `<ref>`, and writes its
   line to `notes.md`. When another open epic covers the defect, pass that
   epic with `--epic <epic-ref>`.

   Each flag applies to every entry of the call. When the filing skill
   asks for another label on some entries, file those entries in a call of
   their own, with a flag such as `--label self-improve`.

   The command files only in the project of `<ref>`. When the filing skill
   sends an entry to another project, file it with `aven add` as that skill
   says, but with `--status backlog`. Then link it with
   `aven related add <new-ref> <ref>`, and write its line in `notes.md`.
4. When the command fails, repair the cause that its error names, and run
   it again. It finishes the task that it created before the error, and it
   does not file an entry twice.

Do not wait for the user to ask for these tasks, and do not reproduce a
defect before you file it. The implementer of the new task confirms the
fault in a later run.

The action of a `landable` result gives the `file` command of its
follow-ups. Choose the project and the labels of each follow-up in the same
way.

`file` reads only `defects` and `followups`. When only the `notes` of a
result report a defect, file it with `aven add --status backlog`, and give
it the labels, the epic, the link, and the line in `notes.md` yourself.

## Rules

- **Review cap:** the program caps each task at 2 review rounds and one
  final cycle, and the `--rounds` flag of `init` or `config` changes the
  cap. An `unconverged` task whose last reviewer tested a fix gets at most
  two relaunches in a run, whether or not another task waits for it. Its
  `ACTION` line names the relaunch or the note, so do not count the
  relaunches yourself. Agents must not learn either cap, because an agent
  that knows a cap rushes or softens its work near it. Keep both caps out of
  everything that agents read: `rules.md`, the `--sync` reason, and each
  note on a task. Describe the open findings there instead of the count of
  rounds or relaunches.
- **Pushes:** ask the user before the first push. After that, push only
  when a task requires a pushed commit. With a `pr` target, the user asked
  for one pull request per task, so push the branch of each proposed task
  without a question. When the remote rejects a push, record the rejection
  for the report and continue.
- **Messages to agents:** never send a message to an agent of a task,
  because `step` starts a new agent for each part of the work. To change the
  course of a task, stop its agent and relaunch the task with
  `aven-ultra close args <ref>`.
- **Results:** act only on what `step` prints. The reply of an agent does
  not hold its result.
- **Stash:** never run `git stash`. All worktrees share one stash list.
- **Leftover work:** a run resumes only the branches and the worktrees that
  it created. When a command names the work of an earlier run, take the
  steps that its output gives. Record each pull request that you find in
  `notes.md`.
- **Disk:** when `watch` prints `DISK`, free space on each file system that
  the lines name. Clean the build caches only while no landing and no check
  runs, because a cache clean races running builds. Start with what the
  check and the hooks do not reuse, such as unused container volumes. When
  you cannot free enough space, lower the floor that the line names with
  `aven-ultra close config`, and record the change in `notes.md`.

## User messages

In each message to the user, write a ref as a link, such as
`[APP-7KQ9](aven://APP-7KQ9)`, so that the user can click it. Write the
plain ref in commands, in `notes.md`, and in notes on a task.

Handle each message that the user sends during the run yourself. The agents
do not see it. When the user asks to stop or to change a task, stop its
agent with TaskStop, and then note or relaunch the task. When the message is
about other work, continue the run beside that work.

When the user asks for no new tasks in the run, close the queue as the
Closed queue section of `setup.md` says, and continue to file defects.

## Notes

Append to `notes.md` in the run directory when something happens that the
final report requires, because compaction drops whatever exists only in
your context. Record:

- Each hand fix, each conflict that you resolved, and each landing without
  a full final review.
- Each task that you file without `aven-ultra close file`, with the task
  that reported it. `file` writes the line of each task that it files.
- Each task that the filters keep from the run, with the reason that
  `init` or `triage` printed. Also record each task that `init` moved only
  because a moved task waits for it.
- Each limit that you lowered to fit the memory, with the reason.
- Each artifact that a task made stale, such as a recorded demo.
- Each behavior change that the user should know about.
