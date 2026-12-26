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
records. Workflow agents write and review the code. Runs last for days, so
keep diffs and logs out of your context, and read one only when a landing
fails.

The arguments set these values:

| Argument | Example | Effect |
| --- | --- | --- |
| A number | `3` | How many tasks run at the same time. The default is 5. |
| A target | `on release/v1`, `as pull requests` | Where the tasks land. By default, each task lands as one commit on the default branch. |
| The ref of an epic | `APP-7KQ9`, `everything except APP-7KQ9` | The run closes only the children of the epic, or it leaves them out. |
| A status, a priority, or a label | `only bugs`, `medium priority and up` | Filters that narrow the queue. |
| A model for a role | `opus-5-5 for the reviewers` | The agents of that role run on the model. |
| Another `aven list` filter | `--has-metadata review` | You pass it to each `untriaged` command. |

## Tools

`${CLAUDE_SKILL_DIR}/scripts` holds both tools. Run `ultraclose.py` from
inside the repository.

| Tool | Purpose |
| --- | --- |
| `ultraclose.py` | Keeps the run state, picks tasks, creates worktrees, lands tasks, and files the defects that agents report. `--help` lists its commands, and `<command> --help` lists the flags of one. |
| `close-task.js` | A Workflow script that takes one task from implementation through review. |

Both tools print what you do next, so act on their output:

- `status`, `triage`, `next`, `stopped`, `opened`, and `land` print an
  `ACTION` line. `merged` prints one when it lands the task.
- Each Workflow result carries an `action` field.
- Each command that refuses its task names the command that removes the
  cause.

A home-manager switch can replace this skill during a run. Each `ACTION`
line then tells you to read `SKILL.md` again before you take its action,
and the text of that file replaces this text.

`${CLAUDE_SKILL_DIR}/references` holds one procedure per file. Read a file
when its case arises, or when an `ACTION` line names it. After a
compaction, read it again before you continue its procedure:

| File | Read it |
| --- | --- |
| `setup.md` | Before you start a run, change its config, or triage a task |
| `resume.md` | When you continue a run in a new session, when a usage limit or an expired login stops a launch, or when Workflow refuses one |
| `landing.md` | When a landing fails, is slow, or leaves a failed command |
| `pull-requests.md` | When a landing ends with `PR`, and when a pull request merges, closes, or has a conflict |
| `repositories.md` | When a task changes another repository |
| `report.md` | When the run ends or the user stops it |

The run directory holds everything that must outlive your context:
`state.json`, `rules.md`, `notes.md`, `logs/`, and `tasks/<ref>/`. The
directory of a task holds its task file, its commit message (`msg.txt`),
its review history, and the summary and the notes of its change. Do not
create or remove a task directory yourself, because the script reads the
directory as the record that this run started the task.

## Start

Run `ultraclose.py status`, and take the action of its `ACTION` line. The
script decides whether this session continues the run of the repository.
When `status` fails with `no run found`, or because the run belongs to
another host, start a run as `setup.md` says.

## Loop

The queue is every open task that is not an epic and that passes the
filters of the run. It includes each such task that anyone files during
the run. Repeat until the run ends:

1. Run `ultraclose.py next`. It starts one task per free slot, and it
   prints one input object per started task. No two running tasks share a
   file outside the shared globs.

   A landing with the result `OK` or `PR` runs `next` itself. In a turn
   that acts on such a landing, run this step only after one of these
   actions, because each of them can let a task start:
   - A triage that adds tasks, a config change, or a landing that you
     start.
   - The commands `leftover` and `merged`.
   - The commands `set <ref> noted`, `set <ref> closed`,
     `set <ref> landed`, and `set <ref> pending`.
2. Launch one Workflow per object:
   `Workflow({scriptPath: <script>, args: <object>})`. For `<script>`, pass
   the `script` field of the object, never the `close-task.js` of the skill
   directory. Do not set a model in the call, because the object names the
   model of each role.
3. Keep `ultraclose.py watch` running in a background Bash call. It exits
   with a `DISK` line when a watched file system is low, and with an
   `ENDED` line when the run ends. Start it again after you act on a
   `DISK` line, and after you add tasks to an ended run.
4. End the turn. Each Workflow completion wakes you with a result. Unless
   the User messages section says otherwise, take the action that the
   `action` field of the result gives. File its `defects` in the same turn,
   as the Defects section says.

   A notification shows only the first 8000 characters of a result. The
   `<result>` of a longer one ends with `(truncated <n> chars, full result
   in <output-file>)`, and it can lack fields such as `defects` and
   `followups`. Read the whole result with `jq .result <output-file>`
   before you act on it.

When `next` or a landing prints an empty list, triage the tasks that
`ultraclose.py untriaged --project <key>` lists, as `setup.md` says. Then
run `next` again when the triage added a task. When the `ACTION` line after
the list names a usage limit or an expired login, take that action
instead.

When a usage limit or an expired login stops an agent, its Workflow
returns `error` or `unconverged`, and the action of the result starts with
`ultraclose.py stopped`. When that command finds one of them, the launch
does not count as the one relaunch of the task. No task starts again until
you check that the limit has reset, or until the user runs `/login`, as
`resume.md` says. The command does not recognize every error text of an
expired login, and `resume.md` gives an example of a missed text.

These commands act on one task outside the loop:

- `ultraclose.py args <ref>` relaunches a task. It keeps the work in the
  worktree. `--sync '<reason>'` first merges the base branch and repairs
  what the reason names. `--final` sends a slow task to its last review
  cycle. When a Workflow still runs the task, stop it before the relaunch.
- `ultraclose.py set <ref> noted --note '<reason>'` ends the work on a task
  for this run, and it keeps the branch. It prints a `stuck` line for each
  pending task that waits for a noted task. Note those tasks too.
- `ultraclose.py set <ref> closed --note '<evidence>'` closes a task that
  does not need a change.
- `ultraclose.py set <ref> landed` closes a task whose change the base
  branch holds. Run it only when an `ACTION` line says so.

Keep every epic open while one of its children is open. Set an epic to
`done` when its last child lands. The `Miscellaneous` epic of the project
remains open, because it collects each later standalone task.

## Landing

Run `ultraclose.py land <ref> --next` in a background Bash call as soon as
a task is ready. Landings queue on a lock. The command merges the base
branch into the worktree, runs the check, and lands the task on the target
of the run. Then it runs `next`.

Each fixer also merges the base branch into its worktree, and the review
after the fixer covers that merge. So do not merge the base branch into a
worktree by hand.

Start each landing with `run_in_background`, never with a trailing `&` in
a foreground Bash call. Some hosts stop each process of a foreground call
when its shell exits, and the landing then leaves its squash in the main
checkout.

Take the action that the `ACTION` line gives. After an `OK` or a `PR`
result, launch the objects of the list that follows the `RESULT` line.
Skip each object whose task you relaunched after the landing started,
because a Workflow runs that task already.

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
3. File the other entries with
   `ultraclose.py file <ref> <output-file> D1 D2`. `<output-file>` is the
   path that the `<output-file>` tag of the notification names. `D1` is the
   first entry of `defects`.

   The command creates each task with its type as a label. It adds the
   task to the `Miscellaneous` epic, links it to `<ref>`, and writes its
   line to `notes.md`. When another open epic covers the defect, pass that
   epic with `--epic <epic-ref>`.

   Each flag applies to every entry of the call. When the filing skill
   asks for another label on some entries, file those entries in a call of
   their own, with a flag such as `--label self-improve`.

   The command files only in the project of `<ref>`. When the filing skill
   sends an entry to another project, file it with `aven add` as that skill
   says. Then link it with `aven related add <new-ref> <ref>`, and write
   its line in `notes.md`.
4. When the command fails, repair the cause that its error names, and run
   it again. It finishes the task that it created before the error, and it
   does not file an entry twice.

Do not wait for the user to ask for these tasks, and do not reproduce a
defect before you file it. The implementer of the new task confirms the
fault.

The action of a `landable` result gives the `file` command of its
follow-ups. Choose the project and the labels of each follow-up in the same
way.

`file` reads only `defects` and `followups`. When only the `notes` of a
result report a defect, file it with `aven add`, and give it the labels, the
epic, the link, and the line in `notes.md` yourself.

## Rules

- **Review cap:** the Workflow caps each task at 2 review rounds and one
  final cycle, and the `--rounds` flag of `init` or `config` changes the
  cap. Agents must not learn the cap, because an agent that knows it
  rushes or softens its work near it. Keep the cap out of everything that
  agents read: `rules.md`, the `--sync` reason, and each note on a task.
  Describe the open findings there instead of the round count.
- **Pushes:** ask the user before the first push. After that, push only
  when a task requires a pushed commit. With a `pr` target, the user asked
  for one pull request per task, so push the branch of each proposed task
  without a question. When the remote rejects a push, record the rejection
  for the report and continue.
- **Messages to agents:** never send a message to a Workflow agent by id.
  The message resumes a second copy of the agent. Relaunch the task with
  `ultraclose.py args <ref>` instead.
- **Stash:** never run `git stash`. All worktrees share one stash list.
- **Leftover work:** a run resumes only the branches and the worktrees that
  it created. When a command names the work of an earlier run, take the
  steps that its output gives. Record each pull request that you find in
  `notes.md`.
- **Disk:** when `watch` prints `DISK`, free space on each file system
  that the lines name. Clean the build caches only while no landing and no
  check runs, because a cache clean races running builds. Start with what
  the check and the hooks do not reuse, such as unused container volumes.
  When you cannot free enough space, lower the floor that the line names
  with `ultraclose.py config`, and record the change in `notes.md`.

## User messages

Handle each message that the user sends during the run yourself, and keep
a message about other work away from the agents.

Workflow relays the latest message that the user typed in a turn to every
agent of a Workflow that you launch in that turn. It presents the message
as the user request behind the run. So an agent that reads a message about
other work might abandon its task or act on the message.

When the user sends a message about other work, do not launch a
`close-task.js` Workflow in the turn that receives it. Run `next`, each
relaunch, and each launch in the turn that the next notification starts.
Take them in the turn of the message only when no Workflow and no landing
is running, because no notification comes then. Launch a Workflow that the
user asks for in the turn of the request.

When a result gives a user message about other work as the reason for its
status, the status says nothing about the task. Relaunch the task with
`ultraclose.py args <ref>` in place of the action that the result gives.

## Notes

Append to `notes.md` in the run directory when something happens that the
final report requires, because compaction drops whatever exists only in
your context. Record:

- Each hand fix, and each landing without a full final review.
- Each task that you file without `ultraclose.py file`, with the task that
  reported it. Say whether the filters of the run leave it out. `file`
  writes the line of each task that it files.
- Each task that the filters keep from the run, with the reason that
  `init` or `triage` printed. Also record each task that `init` moved only
  because a moved task waits for it.
- Each limit that you lowered to fit the memory, with the reason.
- Each artifact that a task made stale, such as a recorded demo.
- Each behavior change that the user should know about.
