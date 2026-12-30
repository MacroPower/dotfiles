# Questions

Ask the user only when an `ACTION` line says `ask` or says to run `asks`,
or when the user asks for the open questions.

After `asks` prints a batch, the user is answering until no question is
open. At every other time, the program says `ask` only when a question is
open, no agent runs, and no task can start. So the run reviews every
task that it can before it stops for the user. While the run is paused,
no task can start, so the program says `ask` after the last agent ends.

While the user is answering, the run keeps offering the open questions,
even when agents run. An `ACTION` line that starts tasks also says to
run `asks` again. Start and launch those tasks, then run `asks` in the
same turn.

1. Run the `asks` command that the `ACTION` line gives.
   `aven-ultra review asks` prints the ids of every open ask and an `asks`
   list. Each entry holds the kind of one ask, its task, its evidence, and
   its options.

   When more than 10 asks are open, the line gives
   `aven-ultra review asks --short`, because the full entries fill your
   context. It prints one line per ask, with its id, its kind, its task,
   and its title. Group the asks by those lines. Before each dialog, run
   `aven-ultra review asks <id>...` for the full entries of the asks that the
   dialog covers. When the user asks for the open questions, pick the
   command by the number of open asks that `status` lists.
2. Settle each ask that your session answers, as the Settling section
   says.
3. Compare the other asks, and group them as the Merging section says.
4. Write one question per group, as the Writing questions section says,
   and call `AskUserQuestion` with at most 4 of them. Put the questions
   of one task into the same dialog, together with each question of
   another task that has an option to close that task. An answer that
   closes the task or moves it to another project ends the questions that
   you left for a later dialog.
5. For each question, run `aven-ultra review answer <id>... '<answer>'` with
   the id of each ask that the question covered. Pass the label of the
   option that the user chose, or the text that the user typed in its
   place. `answer` drops the `(Recommended)` mark from a label. When an
   agent ends during the dialog, run `step` for it after the last
   `answer`.

   When an answer closes a task or moves it to another project, record it
   after the other answers of the dialog. Such an answer ends each open
   question of the task. Record each answer that closes a task before each
   answer that moves one. When both concern the same task, the close ends
   the Triage ask, so do not run `answer` for the move.
6. Take the action of the last `answer` in the same turn, because a
   notification does not follow an answer. When the dialog left an ask
   open, that action sends you to `aven-ultra review status`. While asks are
   open, the action of `status` sends you to `next` when a task can
   start, and then back to `asks`. When no task can start, it sends you
   straight to `asks`. After the last ask, it gives the next step of the
   run.

When the user dismisses the dialog or asks to stop the questions, run
`aven-ultra review defer`. It ends every open question without an answer and
writes each one into its task as a note, so a later run or a later reader
finds it. A task that waited only for those questions ends its review.
It also gets a note for each answer that no launch applied, such as a
fix from the review of another task.

`defer` also ends each issue that the user accepted and whose task you
did not file yet. The note of such an issue says that the user accepted
it. `defer <id>...` ends only the named asks.

The program asks four kinds of question:

| Kind | Options | Effect of the answer |
| --- | --- | --- |
| A question of the agents | The options that the agents wrote | The next launch of the task writes the decision into the task. An option with a `closes` list also closes each task of that list, as the Closes section says. |
| Close | `Close`, `Keep open` | `Close` sets the task to `done` or `canceled`. `Keep open` sends the task through the review again as a valid task. |
| Triage | `Apply`, `Keep` | `Apply` sets the proposed status, priority, or project. A move to another project ends the review and the open questions of the task, and this run does not launch the task again. |
| New issue | `Create and review`, `Skip` | `issues.md` gives your steps after `Create and review`. |

`answer` records each decision in a note on the task, and the agents of a
later launch treat that note as settled. When an `ACTION` line says that
the user answered in their own words, the program changed nothing beyond
what the line names. Read the answer, and do what it asks.

## Closes

An option of the agents can close a task, such as another task that covers
a part of the task under review. The `closes` list of the option names
each such task, the kind of the close, and the task that survives a
duplicate. When the user picks the option, pass its label to `answer`.
`answer` then sets each task of the list to `done` or `canceled`, writes
the decision into it as a note, and prints a `CLOSE` line. Do not close
the task yourself.

The close also ends each open question, Close ask, and Triage ask of the
closed task. Do not run `answer` for such an ask after the close. When a
later answer also covers asks of other tasks, leave the id of the ended
ask out of it.

The close can end a question that still matters, such as one about a risk
that the task does not cover. Report each such question as the Ended
questions section says.

`answer` reads a close only from the label. When the user decided in other
words to close a task, or picked an option that you added, close that task
by hand after `answer`:

1. When an agent of the task runs, wait until its review ends.
2. Write the decision into the task with
   `aven note <ref> 'Review decision: the user closed this task as <kind>. <why>'`.
   For `<kind>`, give `fixed`, `duplicate of <surviving-ref>`, `invalid`, or
   `wontfix`.
3. For a duplicate, link the two tasks with
   `aven related add <ref> <surviving-ref>`.
4. Close the task with `aven edit <ref> --status done` when a commit
   already resolved it, and with `--status canceled` in every other case.

## Ended questions

These events end the open questions of a task without an answer:

- A close of the task.
- A move of the task to another project.
- `aven-ultra review set <ref> noted`.

The program writes each ended question into the task as a note. The command
that ended it prints an `ENDED` line with the id, the task, and the
question. When someone closed or moved the task outside the run, `next` or
`asks` writes the note, and a warning gives the question. After a move or
`set`, the task remains open, so the program also reports its Close ask in
this way. It does not report the Close ask of a closed task.

For each question that an `ENDED` line or a warning gives:

1. Tell the user the question, and say what ended it.
2. When the user already answered it in the same dialog, write the answer
   into the task with
   `aven note <ref> 'Review decision: the review asked: <question> The user answered: <answer>'`.
   aven still finds a moved task by the ref that the line gives. Then do
   what the answer asks. When the answer closes a task that is still open,
   close that task by hand, as the Closes section says.
3. When it still matters and the user has not answered it, ask it in a
   dialog of its own. Write the answer into the task with the same command,
   and do what the answer asks.

## Settling

Your session often holds the answer to a question of the agents. Answer
such a question yourself, and ask the user only the rest:

```sh
aven-ultra review answer <id>... '<answer>' --orchestrator '<reason>'
```

Settle a question only when the session already answers it:

- The user decided the point in this session, such as in a message or
  in the answer to another ask.
- The session checked the fact, such as in the code, a command output,
  or the docs of a tool.

Ask the user when the answer takes a judgment of your own, even when you
have a pick. Put that pick first as the recommended option. The program
refuses `--orchestrator` for Close, Triage, and New issue asks, and for an
option with a `closes` list, because those decisions belong to the user.

The note on the task opens with `Orchestrator answer:` and gives your
reason, so no agent credits the user with the answer. In your next
message to the user, list each ask that you settled with its id, its
task, your answer, and your reason. `status` also lists them.

The user can overturn one at any later point. Pass the user's answer with
`aven-ultra review answer <id> '<answer>'`. The task then records the
decision of the user, and a settled task returns to pending for
another launch. A closed task and a task that moved to another project
do not return to pending.

## Merging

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
  of them, and you file one task for all of them with `file --merge`, as
  `issues.md` says.
- One question can offer to create many issues that differ from each
  other. Pass its answer to `answer` with the id of each of them, and
  `file` then files one task per issue.

Pass `--asked '<question>'` to `answer` when the question that the user
saw covered several asks or asked something else than its ask. Each
covered task then records that question with the answer, so the note
states what the user decided.

## Writing questions

The data of an ask is your input, not the text of the dialog. Write each
question so that the user can decide from the dialog alone, because the
dialog can hide your earlier output:

- Name the task by its ref and its title, and give the evidence of the
  ask. Write the plain ref, because the dialog shows a markdown link as
  raw text. Add what your session knows about the point, such as an earlier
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
- For a Close ask of the kind `wontfix`, the fault or the gap is real, and
  the user decides whether the work is worth its cost. State in the
  question who meets the fault and how often, what happens when nobody
  does the work, and what the work costs.
- For a question of the agents, you may reword the question and its
  options, and you may add an option. `answer` records the text that you
  pass as the decision of the user. When the chosen label does not state
  the decision on its own, pass the label with its description, such as
  `'Retry: retry three times, then fail'`.
- For an option with a `closes` list, keep the label and pass only the
  label, because `answer` closes the tasks on that label. Name each task
  that closes in the description of the option.
- Keep each header to 12 characters or fewer, and give each question 2
  to 4 options.
