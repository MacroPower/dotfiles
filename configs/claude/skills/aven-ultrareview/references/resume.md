# Resume

## Interrupted run

After a model switch or in a new session, run `ultrareview.py status`.
When it prints an `expired login` line, first take the steps of the
Expired login section. When it prints a `usage limit` line, check the limit
first, as the Usage limits section says. The Workflows of an earlier
session do not run any more. Relaunch each inflight task with
`ultrareview.py relaunch <ref>`, and launch the script of the `LAUNCH`
line that it prints, as the Loop section of `SKILL.md` says. The agents
find the earlier rounds in `history.md`.

Then take the `ACTION` line of `status`, and continue the loop.

When the run is paused, relaunch the inflight tasks as well, because their
reviews started before the pause. When the user already asked to continue
the run, run `ultrareview.py resume` after the relaunches, and take its
action.

## Usage limits

Claude Code ends an agent that reaches a usage limit with an error such as
`You've hit your weekly limit`. `result` finds that error in the output
file. It then does these things:

- It stores the questions, the proposal, the issues, and the fixes of the
  agents that finished. A task with a question waits for the user.
- It returns a task without a question to pending. The launch does not
  count as an error, so the task keeps its one relaunch.
- It keeps the finished rounds. The next launch starts at the round of the
  agent that the limit stopped. It does not apply an answer or a fix that
  the task already holds.
- It records the limit. `status` prints it in the `usage limit` line, and
  `next` does not start a task.

Take these steps:

1. Do not launch a Workflow. Run `result` for each other Workflow that
   ends.
2. Tell the user the text of the limit, which often names the time of the
   reset. To continue without the user, start one background command that
   sleeps until a few minutes after that time. Then end the turn.
3. After the reset, start one agent with the prompt `Do not use a tool.
   Reply with the word ok.` Run it on the model that the `usage limit` line
   names, such as with the `model` value `fable` for `claude-fable-5-2`. A
   limit can cover one model only, so an agent on another model does not
   check it.
4. When the agent replies, run `ultrareview.py next --usage-reset`, and
   take its action. In a new session, first relaunch each inflight task,
   as the Interrupted run section says.
5. When the limit stops the agent as well, go back to step 2.

## Expired login

When the login of Claude Code expires, each running agent ends with an
error such as `Login expired`. `result` finds that error in the output
file. It keeps the same parts of the result as after a usage limit, and
the launch does not count as an error. It records the expired login.
`status` prints it in the `expired login` line, and `next` does not start
a task.

`result` does not recognize every error text of an expired login. It
misses texts such as these:

- `Failed to authenticate. API Error: 401 OAuth token has expired`, which
  a session of `claude -p` can write
- `Login expired · Run /login to sign in again, or re-authenticate your
  Anthropic profile`

A launch that ends with such an error counts as an error of the task. The
`ACTION` line does not name the login, and the run does not record it.

The login does not renew itself, and a launch before the user signs in
fails the same way. Take these steps:

1. Do not launch a Workflow. Run `result` for each other Workflow that
   ends.
2. Ask the user to run `/login`, and end the turn. When the user already
   signed in after the error, skip this step.
3. After the user signs in, run `ultrareview.py next --signed-in`, and take
   its action. In a new session, first relaunch each inflight task, as the
   Interrupted run section says, unless `status` also prints a `usage
   limit` line.

When `status` also prints a `usage limit` line, the action of step 3 names
that limit. Then take the steps of the Usage limits section. In a new
session, relaunch the inflight tasks only after the agent of that section
replies, because an earlier relaunch fails at the limit.

## Refused launches

Workflow asks the user to review each script before it runs it.
Interactive sessions show that review for each launch. In a headless
session, such as one that `claude -p` starts, nobody can answer the
review. So each launch there fails at once with the error `Review dynamic
workflow before running`.

When a launch fails with that error, stop launching Workflows. Tell the
user to resume the session with `--allowedTools Workflow` after the
prompt. The flag takes each word after it as a tool name, so the prompt
must come before it:

```sh
claude -p --resume <session> "continue the run" --allowedTools Workflow
```

For `<session>`, give the session id that the `session` line of
`ultrareview.py status` names. The resumed session keeps that id. Each
task whose launch failed is still inflight, and no Workflow runs it. After
the resume, launch the script of each `LAUNCH` line whose launch failed
again. When your context no longer holds the line of such a task, run
`ultrareview.py relaunch <ref>` for the task, and launch the script of the
line that it prints.

A headless run that starts with the flag does not fail this way:

```sh
claude -p "/aven-ultrareview 3" --allowedTools Workflow
```
