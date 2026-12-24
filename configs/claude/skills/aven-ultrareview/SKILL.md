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
the user. Workflow agents read the code, run the tests, and edit the
tasks. Runs can last for days, so keep task text and findings out of your
context.

The arguments set these values:

| Argument | Example | Effect |
| --- | --- | --- |
| A number | `3` | How many tasks run at the same time. The default is 5. |
| Task refs | `APP-7KQ9 APP-7KQ0` | The run reviews only these tasks. |
| The ref of an epic | `APP-7KQ1` | The run reviews only the children of the epic. |
| A status, a priority, or a label | `only bugs` | One filter per dimension narrows the queue. |
| A model for a role | `opus-5-5 for the reviewers` | The agents of that role run on the model. |
| A pass | `a second round` | The run reviews each task again. |

## Tools

`${CLAUDE_SKILL_DIR}/scripts` holds both tools. Run `ultrareview.py` from
inside the repository.

| Tool | Purpose |
| --- | --- |
| `ultrareview.py` | Keeps the run state, starts tasks, writes the review marker and the notes, stores each question for the user, and files the accepted issues. `--help` lists its commands, and `<command> --help` lists the flags of one. |
| `review-task.js` | A Workflow script that takes one task through review and revision. |

Each command of `ultrareview.py` that changes the run ends with an
`ACTION` line. Take the action that the line gives. The script reads the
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
| `resume.md` | When another session ran the run, when a usage limit or an expired login stops a launch, or when Workflow refuses one |

The run directory holds everything that must outlive your context:
`state.json`, `rules.md`, `notes.md`, `fixes.md`, and `tasks/<ref>/`. The
script writes `fixes.md`, which lists the queued fixes to the text of
tasks, as `issues.md` says. The directory of a task holds the task as it
was before the review (`before.md`), the history of its findings
(`history.md`), and each issue that its agents reported
(`issues/<n>.md`).

## Start

Run `ultrareview.py status`, and act on what it prints:

- **An `ACTION` line:** the repository has a run that has not ended.
  Continue that run. Change its limit, its rounds, and its models to the
  arguments with `ultrareview.py config`. When the `session` line names
  another session, follow `resume.md` first. When the `ACTION` line says that
  the run is paused, run `ultrareview.py resume` only when the user asked
  to continue the run after the pause, such as when they start this skill
  again.

  The filters and the epics of a run are fixed. When the arguments name
  others, tell the user, and ask whether to continue the run.
- **An `ended` line, the error `no run found`, or an error that the run
  belongs to another host:** start a run with `ultrareview.py init`, as
  `setup.md` says.

## Loop

Repeat until `ultrareview.py status` prints an `ended` line:

1. Run `ultrareview.py next`. It starts at most one task per free slot,
   and it prints one `LAUNCH <ref> <script>` line per started task. It
   adds each task that joined the queue by itself. It holds a task back
   while a related task must settle first, and `status` names that task.
   It ends the review of a pending or waiting task that moved to another
   project, and a warning names that task.
2. Launch one Workflow per `LAUNCH` line:
   `Workflow({scriptPath: "<script>"})`. For `<script>`, pass the path of
   the line, never the `review-task.js` of the skill directory. The script
   of the line holds the input of its launch, so do not read it, and do
   not pass `args`. Do not set a model in the call.
3. End the turn. Each Workflow completion wakes you with a notification.
   When the `ACTION` line of `next` says to run `asks` instead, follow
   `questions.md`.
4. For each completion notification of a task, run
   `ultrareview.py result <ref> <output-file>` with the path that the
   `<output-file>` tag of the notification names. Then take the action
   that it prints. A notification with the status `failed` does not hold
   a `<result>`, and you run the same command for it. The `<result>` of a
   notification holds only the status and the start of the reason for it.
   Before you run `result`, check the `reason` field as the User messages
   section says. `result` reads the whole result from the output file, so
   read that file yourself only when an error of `result` tells you to.

`result` writes the marker and the notes of the task, stores each question
for the user, and sets the state of the task. Do not copy a result into a
note yourself, and do not act on its status in another way. A waiting task
does not hold a slot, so the run continues with the other tasks.

When a usage limit stops an agent, `result` keeps what the finished agents
returned, and the launch does not count as an error of the task. The
`ACTION` line then says to stop launching. `next` starts a task again only
after you check that the limit has reset and pass `--usage-reset`, as
`resume.md` says. An expired login stops the run in the same way. Then ask
the user to run `/login`, and pass `--signed-in` after the user signs in.
`result` does not recognize every error text of an expired login, and
`resume.md` gives an example of a missed text.

When the user asks to pause the run or to stop starting reviews, run
`ultrareview.py pause`. The Workflows that run can finish, and you still
run `result` for each one and ask the open questions. `next` does not
start a task, and each `ACTION` line says that the run is paused. The
pause outlives the session. When the user asks to continue, run
`ultrareview.py resume`, and take its action.

These commands act on one task outside the loop:

- `ultrareview.py relaunch <ref>` starts an inflight task again, and
  prints the `LAUNCH` line of its new Workflow. It also takes a pending
  task when the run is not paused.
- `ultrareview.py add <ref>...` adds a task to the run, or reviews a
  settled task again when the user asks for it.
- `ultrareview.py set <ref> noted --note '<reason>'` ends the review of a
  task by hand, such as when the user tells you to drop it.

## Rules

- **Fields of a task:** the agents change the description, the title, the
  labels, and the links of a task. Only the user closes a task or changes
  its status, its priority, or its project. Each of those changes reaches
  the user as a question, and `ultrareview.py answer` makes the change that
  the user chose. Make one yourself only when the user decided it in other
  words than an option of the script, as `questions.md` says.
- **Questions:** ask the user only when an `ACTION` line says `ask` or says
  to run `asks`, or when the user asks for the open questions. The run
  reviews every task that it can before it stops for the user. Record each
  answer with `ultrareview.py answer`. When the user dismisses the dialog
  or asks to stop the questions, run `ultrareview.py defer`. A pause of
  the run does not end the questions.
- **Issues:** the agents report each fault outside their task, and they do
  not file a task. The user decides whether an issue becomes a task, and
  `ultrareview.py file` files the task, as `issues.md` says.
- **Round cap:** the Workflow caps each launch at 2 review rounds, and the
  `--rounds` flag of `init` or `config` changes the cap. Agents must not
  learn the cap, because an agent that knows it rushes or softens its work
  near it. Keep the cap out of everything that agents read: `rules.md` and
  each note on a task.
- **Messages to agents:** never send a message to a Workflow agent by id.
  The message resumes a second copy of the agent. Relaunch the task with
  `ultrareview.py relaunch <ref>` instead.
- **Edits by hand:** do not edit a task while its Workflow runs, because
  the agents edit its description under a hash guard. Tell the user the
  same when they ask about an inflight task.
- **A result without a task:** `result` refuses a task that is not
  inflight. An earlier command already applied the result of that launch
  or ended the review of the task, so do not act on it.

## User messages

Handle each message that the user sends during the run yourself, and keep
a message about other work away from the agents.

Workflow relays the latest message that the user typed in a turn to every
agent of a Workflow that you launch in that turn. It presents the message
as the user request behind the run. So when the user sends a message
about other work, do not launch a `review-task.js` Workflow in the turn
that receives it. Run `ultrareview.py next` and launch its Workflows in
the turn that the next notification starts. Launch in the turn of the
message only when no Workflow is running, because no notification comes
then.

When the `reason` field of a notification names a user message about other
work, the status says nothing about the task, whatever the status is. Do
not run `result` for it. Relaunch the task with
`ultrareview.py relaunch <ref>`.

## Notes

Append to `notes.md` in the run directory when something happens that the
final report requires, because compaction drops whatever exists only in
your context. Record:

- Each issue that you sent to an open task, with the task that reported
  it. `ultrareview.py file` writes the line of each task that it files.
- Each answer in the user's own words, and what you did for it.
- Each ask that you settled with `--orchestrator`, with its answer and
  your reason.
- Each task that you noted by hand, with the reason.
- Each limit that you lowered to fit the memory, with the reason.

## Report

End with a report that lists:

- The reviewed tasks, each with its review count.
- The closed tasks, each with the kind of the close.
- The noted tasks, each with its reason. They wait for a later run.
- The decisions of the user: each answer, each applied proposal, and each
  deferred question.
- The asks that you settled, each with its answer and your reason, so
  the user can overturn one.
- The tasks that the run filed for issues, each with the task that
  reported it, and the issues that the user skipped.
- Each limit that you lowered.
