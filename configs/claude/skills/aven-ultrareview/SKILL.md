---
name: aven-ultrareview
description: >-
  Review every open aven task in the current project with parallel agents
  and adversarial verification, before anyone implements the tasks.
argument-hint: "[concurrency] [refs] [filters] [models] [pass]"
disable-model-invocation: true
---

# Aven Ultrareview

**Arguments:** $ARGUMENTS

Review every open task in the project's aven queue, and change only the
aven tasks. Each task gets a loop of adversarial review and revision. The
loop verifies the observations of the task, finds or checks its root cause
and its proposed solution, repairs its form, and answers its open
questions. An implementer can then act on the task without a design
decision of its own.

You are the orchestrator. You schedule tasks, record each result, and ask
the user. Workflow agents read the code, run the tests, and edit the
tasks. Runs can last for days, so keep task text and findings out of your
context.

The arguments set these values:

| Argument | Example | Effect |
| --- | --- | --- |
| A number | `3` | How many tasks run at the same time. The default is 5. |
| Task refs | `APP-7KQ9 APP-7KQ0` | The run reviews only these tasks, as the Scope section says. |
| A status, a priority, or a label | `only bugs` | One filter per dimension narrows the queue. |
| A model for a role | `opus-5-5 for the reviewers` | The Models section says how to set it. |
| A pass | `a second round` | The run reviews each task again, as the Scope section says. |

## Tools

`${CLAUDE_SKILL_DIR}/scripts` holds both tools. Run `ultrareview.py` from
inside the repository.

| Tool | Purpose |
| --- | --- |
| `ultrareview.py` | Keeps the run state, starts tasks, writes the review marker and the notes, and stores each question for the user. `--help` lists its commands. |
| `review-task.js` | A Workflow script that takes one task through review and revision. |

Each command of `ultrareview.py` that changes the run ends with an
`ACTION` line. Take the action that the line gives. The script reads the
state of the run for each line, so the line remains right after your
context drops the text of this skill.

The run directory holds everything that must outlive your context:
`state.json`, `rules.md`, `notes.md`, and `tasks/<ref>/`. The directory of
a task holds the task as it was before the review (`before.md`), the
history of its findings (`history.md`), and each issue that its agents
reported (`issues/<n>.md`). Each host records the path of the run
directory of each repository in the directory that `DOTFILES_SKILL_RUNS_DIR`
names, so every command and every later session of that host finds the run.

The directory of a task also holds its own copy of `review-task.js`,
whose `meta` names the task. Each input object that `next` and `args`
print names that copy in its `script` field. Launch every Workflow from
that path. Never pass the `review-task.js` of the skill directory to
Workflow. Workflow refuses a script file that has more than one hard
link, and store optimisation can add a hard link to a file of the skill
directory.

Workflow asks the user to review each script before it runs it.
Interactive sessions show that review for each launch. In a headless
session, such as one that `claude -p` starts, nobody can answer the
review. So each launch there fails at once with the error `Review dynamic
workflow before running`.

Start a headless run with `--allowedTools Workflow` after the prompt. The
flag takes each word after it as a tool name, so the prompt must come
before it:

```sh
claude -p "/aven-ultrareview 3" --allowedTools Workflow
```

When a launch fails with that error, stop launching Workflows. Tell the
user to resume the session with the flag after the prompt:

```sh
claude -p --resume <session> "continue the run" --allowedTools Workflow
```

For `<session>`, give the session id that the `session` line of
`ultrareview.py status` names. The resumed session keeps that id, so its
`status` does not send it to the Interrupted run entry of the Hazards
section. Each task whose launch failed is still inflight, and no Workflow
runs it. After the resume, launch each object whose launch failed again,
from its `script` field. When your context no longer holds the object of
such a task, run `ultrareview.py args <ref>` for the task, and launch the
object that it prints.

Each launch gets a throwaway worktree at the tip of the base branch, where
its agents build, test, and prototype. `ultrareview.py` removes the
worktree when the result arrives. The worktree belongs to a bare clone of
the repository in the directory that `DOTFILES_SKILL_RUNS_DIR` names. Each
launch first sets the base branch of that clone to the base branch of the
main checkout. A sandboxed command cannot write the worktree records of
the main checkout, and it can write that directory. So a run works the
same in a sandboxed session.

## Scope

The queue is each open task of the project that meets all of these
conditions:

- It is not an epic. The review of each child covers its epic membership.
- Its status is `inbox`, `backlog`, or `todo`. An `active` task has an
  implementer, so the queue leaves it out.
- It passes the filters of the run.
- It has passed fewer reviews than the pass of the run.

The queue includes each such task that anyone files during the run, and
`next` adds those tasks by itself.

The review marker is the metadata key `review`. Its value counts the
reviews that the task has passed, such as `review=1`. `--pass <N>` sets
the pass of a run, and the default is 1.

Each run adds at most one review per task. So after a first run, `--pass 2`
reviews every task a second time. The count starts from the marker at the
first launch of the task in the run. A later approval in the same run, such
as after `add`, writes the same count again.

Tasks whose latest review did not end in an approval lose the marker. So
`aven-ultraclose` can take only reviewed tasks with `--has-metadata
review`.

When the arguments name task refs, pass `--manual` to `init`. Such a run
holds only the tasks that you add with `ultrareview.py add <ref>...`,
whatever their count, their status, and the filters. `add` also sets a
settled task of the run back to pending, for a review that the user asks
for again.

The filter flags are `--status`, `--priority`, and `--label`. Each takes
one value, because `aven list` takes one value per filter. `--status
active` reviews the `active` tasks in place of the other statuses.

`--project` takes the key of the aven project of the repository, not the
prefix of its refs. The `Project:` line of the session-start aven context
gives the key. `aven project list` prints one line per project, with the
key first and the prefix after it.

The agents change the description, the title, the labels, and the links
of a task. Only the user closes a task or changes its status, its
priority, or its project. Never make one of those changes yourself. Each
of them reaches the user as a question, as the Questions section says.

## Setup

1. Run `ultrareview.py status`. Act on what it prints:
   - **An `ACTION` line:** the repository has a run that has not ended.
     Continue that run, and skip the rest of the setup. Change its limit,
     its rounds, and its models to the arguments with `ultrareview.py
     config`. When the `session` line names another session, also follow
     the Interrupted run entry of the Hazards section.
   - **An `ended` line, the error `no run found`, or an error that the run
     belongs to another host:** do the rest of the setup.
2. Find how the project builds and tests itself. Read CLAUDE.md and the
   task runner config. Read the `Local Conventions` of the session-start
   aven context, and run `aven label list`.
3. Run `ultrareview.py init --run <scratchpad>/ultrareview --project <key>`.
   Pass `--limit <N>` for a number in the arguments, and `--pass <N>` for
   a later round. Pass `--manual` when the arguments name refs. Pass one
   filter flag for each status, priority, and label that the arguments
   name. Pass `--model <role>=<model>` as the Models section says. Pass
   `--base <branch>` when the tasks describe another branch than the one
   that the main checkout has checked out.

   `init` refuses while the earlier run holds an unfinished task or an
   open question. Continue that run, or end it first as the error says.
4. Write `rules.md` in the run directory. Every agent reads it, so state
   each rule as an instruction:
   - The commands that build and test the project.
   - Commands that agents must not run, such as a command that changes
     the main checkout from a linked worktree.
   - Whether breaking changes are free. The reviewers judge each proposed
     solution against that policy.
   - The conventions of the tasks: the form of a title, the scope of a
     task, and the epic that each task belongs to. Also state what each
     label means and which project holds which kind of task. The
     `Local Conventions` of the session-start aven context and the
     `track-issue` skill state the form of a title, the scope, and the
     epic.
   - The type of a task: the label that names its Conventional Commits
     type. A task without such a label takes the type that opens its
     title.
   - The old form of a task. State that a task with a Conventional
     Commits title and no type label keeps its old form, and that the
     review accepts that form. Reviewers do not report its title or its
     missing type label as a finding, and revisers do not retitle or
     relabel it. Only a task that carries a type label, or that the run
     files, takes the plain title of the conventions.
   - The template of the description for each type of task. Copy the
     templates of the Filing section of the `track-issue` skill, and add
     the sections that the review fills. Every `fix` template gets Root
     cause, Proposed solution, Alternatives, and Acceptance criteria
     after its last section. Every other template gets Proposed
     solution, Alternatives, and Acceptance criteria before its Open
     questions section. The reviewers report each task that drifts from
     its template, and the revisers rewrite it to the template.
   - A limit of one build or test command per agent, when the memory of
     the machine cannot hold two of them for each task that the limit
     allows. Lower the limit with `ultrareview.py config --limit <N>`
     when one command per agent is still too many, and tell the user.

   Do not state the round cap in `rules.md`, as the Caps section says.
5. Run `aven list --epics --project <key>`. When the project has no
   `Miscellaneous` epic, file it as the `track-issue` skill says. A
   reviser can add a task to an epic but cannot file one, so the epic
   must exist before the first launch.
6. For a run with `--manual`, run `ultrareview.py add <ref>...` with the
   refs of the arguments.

## Loop

Repeat until `ultrareview.py status` prints an `ended` line:

1. Run `ultrareview.py next`. It starts at most one task per free slot,
   and it prints a JSON list with one input object per started task. The
   reviewers of a task read each task that it links with `aven dep`. So
   `next` holds a task back while a task that depends on it is inflight.
   It also holds a task back until each task of the run that it depends
   on settles. `status` names the task that each held task waits for.
2. Launch one Workflow per object:
   `Workflow({scriptPath: <script>, args: <object>})`. For `<script>`,
   pass the `script` field of the object. Do not set a model in the call.
3. End the turn. Each Workflow completion wakes you with a notification.
   When the `ACTION` line of `next` says to run `asks` instead, follow
   the Questions section.
4. For each completion notification of a task, run
   `ultrareview.py result <ref> <output-file>` with the path that the
   `<output-file>` tag of the notification names. Then take the action
   that it prints. A notification with the status `failed` does not hold
   a `<result>`, and you run the same command for it. The notification
   shows only the start of a long result, so never copy a result out of
   it. `result` reads the whole result from the output file.

`result` maps the status of each result to a state of the task:

| Status | State | What `result` writes to the aven task |
| --- | --- | --- |
| `approved` | `reviewed` | The marker with the count from before the run plus 1, and a note with the summary and each minor finding of the final review |
| `needs-user` | `waiting` | Nothing. It stores each question for the user. |
| `close` | `waiting` | Nothing. It stores the proposal to close the task. |
| `unconverged` | `waiting` with a question, and `noted` without one | A note with the open findings. It stores each question for the user. |
| `error`, or an output file without a result | `pending`, and `noted` after a second error | A note after the second error |

Each status other than `approved` also removes the marker of the task.
`result` takes each task one time per launch, and a second call changes
nothing. Do not copy a result into a note yourself, and do not act on the
status in another way. A waiting task does not hold a slot, so the run
continues with the other tasks.

`ultrareview.py set <ref> noted --note '<reason>'` ends the review of one
task by hand, such as when the user tells you to drop it.

## Questions

Ask the user only when an `ACTION` line says `ask` or says to run `asks`,
or when the user asks for the open questions.

After `asks` prints a batch, the user is answering until no question is
open. At every other time, the script says `ask` only when a question is
open, no Workflow runs, and no task can start. So the run reviews every
task that it can before it stops for the user.

While the user is answering, the run keeps offering the open questions,
even when Workflows run. An `ACTION` line that starts tasks also says to
run `asks` again. Start and launch those tasks, then run `asks` in the
same turn.

1. Run `ultrareview.py asks`. It prints the ids of every open ask and an
   `asks` list. Each entry holds the kind of one ask, its task, its
   evidence, and its options.
2. Settle each ask that your session answers, as the Settling section
   says.
3. Compare the other asks, and group them as the Merging section says.
4. Write one question per group, as the Writing questions section says,
   and call `AskUserQuestion` with at most 4 of them.
5. For each question, run `ultrareview.py answer <id>... '<answer>'` with
   the id of each ask that the question covered. Pass the label of the
   option that the user chose, or the text that the user typed in its
   place. `answer` drops the `(Recommended)` mark from a label. When a
   Workflow ends during the dialog, run `result` for it after the last
   `answer`.
6. Take the action of the last `answer` in the same turn, because a
   notification does not follow an answer. When the dialog left an ask
   open, that action sends you to `ultrareview.py status`. While asks are
   open, the action of `status` sends you to `next` when a task can
   start, and then back to `asks`. When no task can start, it sends you
   straight to `asks`. After the last ask, it gives the next step of the
   run.

When the user dismisses the dialog or asks to stop, run
`ultrareview.py defer`. It ends every open question without an answer and
writes each one into its task as a note, so a later run or a later reader
finds it. A task that waited only for those questions ends its review.
It also gets a note for each answer that no launch applied, such as a
fix from the review of another task. `defer <id>...` ends only the named questions.

The script asks four kinds of question:

| Kind | Options | Effect of the answer |
| --- | --- | --- |
| A question of the agents | The options that the agents wrote | The next launch of the task writes the decision into the task. |
| Close | `Close`, `Keep open` | `Close` sets the task to `done` or `canceled`. `Keep open` sends the task through the review again as a valid task. |
| Triage | `Apply`, `Keep` | `Apply` sets the proposed status, priority, or project. |
| New issue | `Create and review`, `Skip` | The Issues section gives your steps after `Create and review`. |

`answer` records each decision in a note on the task, and the agents of a
later launch treat that note as settled. When an `ACTION` line says that
the user answered in their own words, the script changed nothing beyond
what the line names. Read the answer, and do what it asks.

### Settling

Your session often holds the answer to a question of the agents. Answer
such a question yourself, and ask the user only the rest:

```sh
ultrareview.py answer <id>... '<answer>' --orchestrator '<reason>'
```

Settle a question only when the session already answers it:

- The user decided the point in this session, such as in a message or
  in the answer to another ask.
- The session checked the fact, such as in the code, a command output,
  or the docs of a tool.

Ask the user when the answer takes a judgment of your own, even when you
have a pick. Put that pick first as the recommended option. The script
refuses `--orchestrator` for Close, Triage, and New issue asks, because
those decisions belong to the user.

The note on the task opens with `Orchestrator answer:` and gives your
reason, so no agent credits the user with the answer. In your next
message to the user, list each ask that you settled with its id, its
task, your answer, and your reason. `status` also lists them. The user
can overturn one at any later point. Pass the user's answer with
`ultrareview.py answer <id> '<answer>'`. The task then records the
decision of the user, and a settled task returns to pending for
another launch.

### Merging

The reviews of several tasks can ask the same question, report the same
issue, or ask questions whose answers conflict. Never ask the user the
same thing twice, and never ask two questions whose answers can
contradict each other:

- Asks that ask the same thing get one question. Pass the answer to
  `answer` with the id of each of them.
- Asks whose answers conflict, such as two designs of one shared
  component, get one question that names each task and the conflict.
  Write options that settle every ask of the group together.
- One `answer` takes asks of one kind. When a group holds asks of two
  kinds, run `answer` once per kind, with the label or the text that
  fits each kind.
- For issue asks that report one issue, `Create and review` accepts each
  of them, and you file one task for all of them. The Issues section
  gives your steps.

Pass `--asked '<question>'` to `answer` when the question that the user
saw covered several asks or asked something else than its ask. Each
covered task then records that question with the answer, so the note
states what the user decided.

### Writing questions

The data of an ask is your input, not the text of the dialog. Write each
question so that the user can decide from the dialog alone, because the
dialog can hide your earlier output:

- Name the task by its ref and its title, and give the evidence of the
  ask. Add what your session knows about the point, such as an earlier
  answer of the user, a fact that you checked, or a related task.
- When the evidence, the code, or your session supports one option,
  put that option first, add ` (Recommended)` after its label, and say
  why in its description. Recommend nothing when you have no ground for
  a pick.
- For a Close, Triage, or New issue ask, keep the labels of its options,
  because `answer` acts on those labels. You may reword their
  descriptions. You may add an option of your own, such as a close of
  another kind. `answer` passes such an option to you as the user's own
  words.
- For a question of the agents, you may reword the question and its
  options, and you may add an option. `answer` records the text that you
  pass as the decision of the user. When the chosen label does not state
  the decision on its own, pass the label with its description, such as
  `'Retry: retry three times, then fail'`.
- Keep each header to 12 characters or fewer, and give each question 2
  to 4 options.

## Issues

The agents report each fault that they find outside their task, and each
second change that a task holds. They do not file a task. Each issue
reaches the user as a question, and the user decides whether it becomes a
task.

Issues are faults that take a change to code, config, or documentation in
a repository. Faults in the text of another aven task are not issues.
Such faults include a wrong claim in its description, a stale title, and
an epic description that misses a child. A task whose only work is to edit
another task is never worth filing. So the agents report such a fault as a
fix, and the user never gets a question about it. `result` hands each fix
to the task that it names and prints a `FIX` line:

- Tasks of the run get the fix in their next launch, and its reviser
  applies it. The launch object passes each fix apart from the answers of
  the user, with the ref of the review that found it. So the agents
  credit the user only with what the user answered, never with a fix.
  Settled tasks go back to pending for that launch.
  When the task settles before that launch, such as after `defer`, the
  script writes the fix into the task as a note.
- Closed tasks and tasks outside the run get the fix as a note.

When a question about an issue still names a fault in the text of another
task, do not file a task for it. Apply the fix to that task yourself when
no Workflow runs for it, or pass that task to `add --issue` so that its
next reviser applies the fix.

After the answer `Create and review`, the `ACTION` line gives the title
of the issue, its type, and the file that holds its description. Take
these steps:

1. Search the skills that your session lists for each skill that covers
   filing a task, and load each one that you find. Search the open tasks
   for a duplicate before you file.
2. File the task in the project of the run, with the title, the type as
   its label, and the description file of the `ACTION` line, such as with
   `aven add --project <key> "<title>" --label <type> --description-file <file>`.
   When the line names several description files, merge them into one
   file in your scratchpad first. Leave the status and the priority of
   the task at their defaults.
3. Link the new task to each reviewed task with the `aven related add`
   commands of the `ACTION` line.
4. Run `ultrareview.py add <new-ref> --issue <id>...` with the id of each
   issue ask that the answer accepted. The run then reviews the new task.
   When an open task already covers the issue, pass the ref of that task
   in place of a new one.

For a second change that a task holds, `add --issue` also sends the first
task through the review again, and its agents remove the moved content.
When you pass a task that the run already holds, `add --issue` gives its
next reviser the description of the issue, because no new task carries it.

The run does not end while an issue waits for its task, and `status`
lists each such issue as `accepted`.

## Caps

The Workflow caps each launch at 2 review rounds, and the `--rounds` flag
of `init` or `config` changes the cap. At the cap, a reviser applies only
the exact fixes of the open findings, and a reviewer checks only those
fixes. Tasks with a `blocker` or a `major` finding then end
`unconverged`, and their findings go into a note. Tasks with only `minor`
findings then settle, and the note of each approved task lists them.

Only `blocker` and `major` findings buy another round. When a round has
findings, all of them `minor`, its reviser applies only their exact
fixes. The launch then settles without another review. A round whose
reviewer proposed a close that did not hold still continues to the next
round.

When the result holds a question, the task waits for the answer of the
user, and the run then launches the task again. Otherwise the task waits
for a later run.

The cap of each launch counts from the first round of that launch, and
the round numbers of `history.md` go on from the earlier launches. The
later launches of a task in one run get these caps:

- 1 review round: each launch that only applies the answers to questions
  and the fixes that the reviews of other tasks hand to the task.
- The full cap: each launch that removes a split, takes a routed issue,
  or follows `add` of a settled task. The launch after a close that the
  user turned down also gets it.

Agents must not learn the cap, because an agent that knows it rushes or
softens its work near it. Keep the cap out of everything that agents
read: `rules.md` and each note on a task.

## Models

Every agent follows the session model unless the run names a model for
the role of that agent. `init` and `config` take one
`--model <role>=<model>` flag per role:

| Role | Agents |
| --- | --- |
| `reviewer` | Each reviewer, and each agent that challenges a proposed close |
| `reviser` | Each reviser |
| `default` | Each agent whose role has no model of its own |

For `<model>`, pass the id of the model, such as `claude-opus-5-5` for
`opus-5-5`. `--model <role>=` removes the model of a role. The `models`
line of `ultrareview.py status` prints the models of the run. Do not edit
the copy of `review-task.js` to set a model.

`ultrareview.py` does not check that Workflow can run a model. Agents
that Workflow cannot start on their model return nothing, and the result
then has the status `error`. Its `action` field names the model of the
role. Correct a wrong model with `ultrareview.py config --model`.

## User messages

Handle each message that the user sends during the run yourself, and keep
a message about other work away from the agents.

Workflow relays the latest message that the user typed in a turn to every
agent of a Workflow that you launch in that turn. It presents the message
as the user request behind the run. So when the user sends a message
about other work, do not launch a `review-task.js` Workflow in the turn
that receives it. Run `ultrareview.py next` and launch its objects in the
turn that the next notification starts. Launch in the turn of the message
only when no Workflow is running, because no notification comes then.

When a result gives a user message about other work as the reason for its
status, the status says nothing about the task. Do not run `result` for
it. Relaunch the task with `ultrareview.py args <ref>`.

## Hazards

- **Messages to agents:** never send a message to a Workflow agent by id.
  The message resumes a second copy of the agent. Relaunch the task with
  `ultrareview.py args <ref>` instead.
- **Edits by hand:** do not edit a task while its Workflow runs, because
  the agents edit its description under a hash guard. Tell the user the
  same when they ask about an inflight task.
- **Interrupted run:** after a usage limit, a model switch, or a new
  session, run `ultrareview.py status`. The Workflows of an earlier
  session do not run any more. Relaunch each inflight task with
  `ultrareview.py args <ref>`, and launch the object that it prints. The
  agents find the earlier rounds in `history.md`.
- **A result without a task:** `result` refuses a task that is not
  inflight. When a result arrives for such a task, an earlier command
  already applied the result of that launch, so do not act on it.

## Notes

Append to `notes.md` in the run directory when something happens that the
final report requires, because compaction drops whatever exists only in
your context. Record:

- Each task that you file for an issue, with the task that reported it.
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
