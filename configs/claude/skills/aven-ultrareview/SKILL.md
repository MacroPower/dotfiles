---
name: aven-ultrareview
description: >-
  Review every open aven task in the current project, or in the epics that
  you name, with parallel agents and adversarial verification, before
  anyone implements the tasks.
argument-hint: "[concurrency] [refs or epics] [filters] [models] [pass]"
disable-model-invocation: true
---

# Aven Ultrareview

**Arguments:** $ARGUMENTS

Review every open task in the project's aven queue, and change only the
aven tasks. Each task gets a loop of adversarial review and revision. The
loop verifies the observations of the task and judges whether the work is
worth doing. It finds or checks the root cause, and it looks for the
simplest solution that keeps the project healthy in the long term. Then it
repairs the form of the task and answers its open questions. An
implementer can then act on the task without a design decision of its own.

You are the orchestrator. You schedule tasks, record each result, and ask
the user. Subagents read the code, run the tests, and edit the tasks.
Runs can last for days, so keep task text and findings out of your
context.

The arguments set these values:

| Argument | Example | Effect |
| --- | --- | --- |
| A number | `3` | How many tasks run at the same time. The default is 5. |
| Task refs | `APP-7KQ9 APP-7KQ0` | The run reviews only these tasks. |
| The ref of an epic | `APP-7KQ1` | The run reviews only the children of the epic. |
| A status, a priority, or a label | `only bugs` | One filter per dimension narrows the queue. |
| A model for a role | `opus for the reviewers` | The agents of that role run on the model. |
| A pass | `a second round` | The run reviews each task again. |

## Tools

Run the commands of `aven-ultra review` from inside the repository. The
program is on `PATH`. It keeps the run state, starts tasks, and decides
which agent of a task comes next. It also writes the review marker and the
notes, stores each question for the user, and files the accepted issues.
`--help` lists its commands, and `<command> --help` lists the flags of one.

Each command of `aven-ultra review` that changes the run ends with an
`ACTION` line. Take the action that the line gives. The program reads the
state of the run for each line, so the line remains right after your
context drops earlier output. A home-manager switch can replace this skill
during a run. The line then tells you to read `SKILL.md` again before you
take its action, and the text of that file replaces this text.

`${CLAUDE_SKILL_DIR}/references` holds one procedure per file. Read a file
when its case arises, or when an `ACTION` line names it. After a
compaction, read it again before you continue its procedure:

| File | Read it |
| --- | --- |
| `setup.md` | Before you start a run |
| `questions.md` | Before you ask the user the open questions |
| `issues.md` | Before you file the task of an accepted issue |
| `resume.md` | When another session ran the run, when a usage limit or an expired login stops an agent, or when the Agent tool refuses one |

The run directory holds everything that must outlive your context:
`state.json`, `rules.md`, `notes.md`, `fixes.md`, and `tasks/<ref>/`. The
program writes `fixes.md`, which lists the queued fixes to the text of
tasks, as `issues.md` says. The directory of a task holds the task as it
was before the review (`before.md`), the history of its findings
(`history.md`), each issue that its agents reported (`issues/<n>.md`), the
files of its agents, and their scratch files (`scratch/`). When the review
of a task passes, the program deletes each file larger than 100 KiB in
`scratch/`.

## Start

Run `aven-ultra review status`, and act on what it prints:

- **An `ACTION` line:** the repository has a run that has not ended.
  Continue that run. Change its limit, its rounds, and its models to the
  arguments with `aven-ultra review config`. When the `session` line names
  another session, follow `resume.md` first. When the `ACTION` line says that
  the run is paused, run `aven-ultra review resume` only when the user asked
  to continue the run after the pause, such as when they start this skill
  again. The Disk rule says when to end a pause of your own.

  The filters and the epics of a run are fixed. When the arguments name
  others, tell the user, and ask whether to continue the run.
- **An `ended` line, the error `no run found`, or an error that the run
  belongs to another host:** start a run with `aven-ultra review init`, as
  `setup.md` says.

## Loop

Repeat until `aven-ultra review status` prints an `ended` line:

1. Run `aven-ultra review next`. It starts at most one task per free slot,
   and it prints one `AGENT <object>` line per started task, which describes
   the first agent of the task. It adds each task that joined the queue by
   itself. It holds a task back while a related task must settle first, and
   `status` names that task. It ends the review of a pending or waiting task
   that moved to another project, and a warning names that task. When a
   warning gives a question that ended without an answer, follow the Ended
   questions section of `questions.md`.
2. Start one agent per `AGENT` line: call the Agent tool with exactly the
   fields of the object. The agent type is `aven-worker`. The prompt names
   the file that holds the assignment, so do not read that file, and do
   not add to the prompt.
3. End the turn. Each agent that ends wakes you with a notification. When
   the `ACTION` line of `next` says to run `asks` instead, follow
   `questions.md`.
4. For each notification of an agent, run
   `aven-ultra review step <ref> <output-file>`, whatever its status is.
   `<ref>` is in the description of the agent, and `<output-file>` is the
   path that the `<output-file>` tag of the notification names. `step`
   reads the result of the agent itself, so do not read the output file.
   Then take the action that it prints.

Agents also notify you while they wait for their own background
commands. `step` then says that the agent has not ended, and it changes
nothing. When it instead names agents that the agent started, run the
command of the `ACTION` line after the notification of each of them.

While the review continues, `step` prints the `AGENT` line of the next
agent. After the last agent, it writes the marker and the notes of the
task, stores each question for the user, and sets the state of the task.
When the review of a task ends, one note lists what the review changed in
the task. Do not copy a result into a note yourself, and do not act on it
in another way. A waiting task does not hold a slot, so the run continues with the
other tasks.

When a usage limit stops an agent, `step` records the limit, and the review
waits for the same agent. The `ACTION` line then says not to start an
agent. `next` starts agents again only after you check that the limit has
reset and pass `--usage-reset`, as `resume.md` says. An expired login stops
the run in the same way. Then ask the user to run `/login`, and pass
`--signed-in` after the user signs in. `step` does not recognize every
error text of an expired login, and `resume.md` gives an example of a
missed text.

When the user asks to pause the run or to stop starting reviews, run
`aven-ultra review pause`. The reviews that run can finish, so you still run
`step` for each agent, start the next one, and ask the open questions.
`next` does not start a task, and each `ACTION` line says that the run is
paused. The pause outlives the session. When the user asks to continue, run
`aven-ultra review resume`, and take its action.

These commands act on one task outside the loop:

- `aven-ultra review relaunch <ref>` starts the review of an inflight task
  over, and it prints the `AGENT` line of the first agent. When an agent of
  the task still runs, stop it with TaskStop first. The command also takes
  a pending task when the run is not paused.
- `aven-ultra review add <ref>...` adds a task to the run, or reviews a
  settled task again when the user asks for it.
- `aven-ultra review set <ref> noted --note '<reason>'` ends the review of a
  task by hand, such as when the user tells you to drop it. It also ends
  the open questions of the task, and its action tells you to report them.

## Rules

- **Fields of a task:** the agents change the description, the title, the
  labels, and the links of a task. Only the user closes a task or changes
  its status, its priority, or its project. Each of those changes reaches
  the user as a question, and `aven-ultra review answer` makes the change that
  the user chose. Make one yourself only when the user decided it in other
  words than an option of the program, as `questions.md` says.
- **Questions:** ask the user only when an `ACTION` line says `ask` or says
  to run `asks`, or when the user asks for the open questions. The run
  reviews every task that it can before it stops for the user. Record each
  answer with `aven-ultra review answer`. When the user dismisses the dialog
  or asks to stop the questions, run `aven-ultra review defer`. A pause of
  the run does not end the questions.
- **Issues:** the agents report each fault outside their task, and they do
  not file a task. The user decides whether an issue becomes a task, and
  `aven-ultra review file` files the task, as `issues.md` says.
- **Round cap:** the program caps each launch at 2 review rounds, and the
  `--rounds` flag of `init` or `config` changes the cap. Agents must not
  learn the cap, because an agent that knows it rushes or softens its work
  near it. Keep the cap out of everything that agents read: `rules.md` and
  each note on a task.
- **Messages to agents:** never send a message to an agent of a task,
  because `step` starts a new agent for each part of the review. To change
  the course of a review, stop its agent and relaunch the task with
  `aven-ultra review relaunch <ref>`.
- **Edits by hand:** do not edit a task while an agent of it runs, because
  the agents edit its description under a hash guard. Tell the user the
  same when they ask about an inflight task.
- **An agent without a task:** `step` refuses a task that is not inflight.
  An earlier command already applied the result of that review or ended
  it, so do not act on the notification.
- **Disk:** when an `ACTION` line says that the disk is low, free space
  before you take the rest of the action. Clean the build caches without
  asking the user, because a question stops a run that nobody watches. The
  agents build all the time, so delete only entries that no build used in
  the last hour. For Go, run
  `find "$(go env GOCACHE)"/[0-9a-f][0-9a-f] -maxdepth 1 -type f -mmin +120 -delete`.
  Go updates the time of an entry at most once per hour, so do not lower
  the 120 minutes. Keep `-maxdepth 1`, because Go does not update the time
  of an executable that lies in a directory of its own. A build that runs
  during the clean can fail once. Ask the user before you delete anything
  else.

  When the disk remains low, ask the user what to delete. Before you ask,
  run `aven-ultra review pause`, unless the run is already paused, and record
  in `notes.md` that this pause is yours. When the user accepts less free
  space, lower the floor with `aven-ultra review config --disk-floor-gb <N>`.
  After the `ACTION` line of `aven-ultra review status` no longer names the
  disk, end a pause of your own with `aven-ultra review resume`, without
  another question. When the user asked for a pause, before or after your
  own, the run remains paused until the user asks to continue. Record each
  step in `notes.md`.

## User messages

In each message to the user, write a ref as a link, such as
`[APP-7KQ9](aven://APP-7KQ9)`, so that the user can click it. Write the
plain ref in commands, in `notes.md`, in notes on a task, and in
`AskUserQuestion`.

Handle each message that the user sends during the run yourself. The agents
do not see it. When the user asks to drop a task, stop its agent with
TaskStop, and then note the task. When the message is about other work,
continue the run beside that work.

## Notes

Append to `notes.md` in the run directory when something happens that the
final report requires, because compaction drops whatever exists only in
your context. Record:

- Each issue that you sent to an open task, with the task that reported
  it. `aven-ultra review file` writes the line of each task that it files.
- Each answer in the user's own words, and what you did for it.
- Each question that ended without an answer, with what ended it.
- Each ask that you settled with `--orchestrator`, with its answer and
  your reason.
- Each task that you noted by hand, with the reason.
- Each limit that you lowered to fit the memory, with the reason.

## Report

End with a report. Write each ref in it as a link, as the User messages
section says. The report lists:

- The reviewed tasks, each with its review count.
- The closed tasks, each with the kind of the close.
- The noted tasks, each with its reason. They wait for a later run.
- The decisions of the user: each answer, each applied proposal, each
  deferred question, and each other question that ended without an
  answer.
- The asks that you settled, each with its answer and your reason, so
  the user can overturn one.
- The tasks that the run filed for issues, each with the task that
  reported it, and the issues that the user skipped.
- Each limit that you lowered.
