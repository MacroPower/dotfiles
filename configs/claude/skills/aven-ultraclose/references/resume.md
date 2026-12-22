# Resume

## Interrupted run

After a usage limit, a model switch, or a new session, the Workflows and
the background commands of the earlier session do not run any more. Bring the run
back in this order:

1. Run `ultraclose.py status`. When it prints a `usage limit` line or an
   `expired login` line, take steps 3 to 5 first, because they do not start
   an agent. Then take the steps of the Expired login section for an
   `expired login` line, and the steps of the Usage limits section for a
   `usage limit` line. Those steps lead back to step 2.
2. Relaunch each inflight task with `ultraclose.py args <ref>`, and launch
   the object that it prints. The agents find the unfinished work in the
   worktree. A landing that ran `next` during the interruption set each
   task of its list to inflight. When you still hold that list, launch its
   objects and do not relaunch their tasks. Do the same with the list that
   `next --usage-reset` or `next --signed-in` printed. When the `ACTION`
   line of `status` or of `next` gives the command that relaunches a task,
   run that command instead, because it can carry `--final` or `--sync`.
3. Land each approved task again. When the earlier session still runs a
   landing, wait for its result first.
4. For each `proposed` line that waits for a push, take the steps of
   `pull-requests.md` with that branch as `head`. The earlier session might
   have opened the pull request before it ended. When the remote holds an
   open pull request of that branch, record it with
   `ultraclose.py opened <ref> <url>` instead. When a `proposed` line gives
   other steps, take those steps.
5. Start `ultraclose.py watch` again in a background Bash call.
6. Fit the run to the arguments, as the Fit to the arguments section
   says, and continue the loop.

## Fit to the arguments

A run that you continue carries the config and the `rules.md` of the tasks
that it started with. List the tasks that the run does not hold with
`ultraclose.py untriaged`, and fit the run to them and to the arguments
with `ultraclose.py config`:

- **Target:** the run keeps its target. When the arguments name another
  one, tell the user, and ask whether to continue the run.
- **Limit, models, and filters:** set each value that the arguments name.
  The run keeps the others. `setup.md` says how to write the flags and when
  the memory requires a lower limit.
- **Other repositories:** add each one that a new task changes, as
  `repositories.md` says.
- **Shared globs:** remove each glob that covers files that two of the new
  tasks must not edit at the same time. Otherwise `next` starts them
  together, and one landing returns `CONFLICT`.
- **Check:** change it when it skips a part of the repository that the new
  tasks change. Then also fit the health command, the disk flags, and the
  step timeout.
- **`rules.md`:** rewrite each rule that the landed tasks made false, and
  remove each exception that the run made for one of them. When the `skill`
  line of `status` names another version, compare the file with the Rules
  section of `setup.md`.

## Usage limits

Claude Code ends an agent that reaches a usage limit with an error such as
`You've hit your weekly limit`. The result of its Workflow does not name
the limit, but the output file of the Workflow does. When an agent returned
nothing, the action of the result starts with this command:

```sh
ultraclose.py stopped <ref> <output-file>
```

When a usage limit stopped the agent, the command records the limit. The
task remains inflight, and it keeps its one relaunch. `status` prints the
limit in the `usage limit` line. `next` and the landings do not start a
task, and `args` refuses each relaunch.

Take these steps:

1. Do not launch a Workflow. Take the action of each other result, because
   a landing does not start an agent. Leave each relaunch that such an action
   names until step 4, and record its full command in `notes.md`.
2. Tell the user the text of the limit, which often names the time of the
   reset. To continue without the user, start one background command that
   sleeps until a few minutes after that time. Then end the turn.
3. After the reset, start one agent with the prompt `Do not use a tool.
   Reply with the word ok.` Run it on the model that the `usage limit` line
   names, such as with the `model` value `fable` for `claude-fable-5-2`. A
   limit can cover one model only, so an agent on another model does not
   check it.
4. When the agent replies, run `ultraclose.py next --usage-reset`, and take
   its action, which names the command that relaunches each task that the
   limit stopped. Then run each relaunch that you recorded in step 1. In a
   new session, then continue with step 2 of the Interrupted run section for
   the other inflight tasks.
5. When the limit stops the agent as well, go back to step 2.

When the user moves the run to another model instead, set the model with
`ultraclose.py config --model`. Then take steps 3 and 4 with an agent on
that model.

## Expired login

When the login of Claude Code expires, each running agent ends with an
error such as `Login expired`. The `ultraclose.py stopped` command finds
that error as it finds a usage limit, and it records the expired login.
The task remains inflight, and it keeps its one relaunch. `status` prints
the error in the `expired login` line. `next` and the landings do not
start a task, and `args` refuses each relaunch.

The command does not recognize every error text of an expired login. It
misses texts such as these:

- `Failed to authenticate. API Error: 401 OAuth token has expired`, which
  a session of `claude -p` can write
- `Login expired · Run /login to sign in again, or re-authenticate your
  Anthropic profile`

After such an error, the `ACTION` line of `stopped` says that neither a
usage limit nor an expired login stopped the Workflow. The launch then
counts as the one relaunch of the task, and the run does not record the
login.

The login does not renew itself, and a launch before the user signs in
fails the same way. Take these steps:

1. Do not launch a Workflow. Take the action of each other result, and
   leave each relaunch that such an action names until step 3. Record its
   full command in `notes.md`.
2. Ask the user to run `/login`, and end the turn. When the user already
   signed in after the error, skip this step.
3. After the user signs in, run `ultraclose.py next --signed-in`, and take
   its action, which names the command that relaunches each stopped task.
   Then run each relaunch that you recorded in step 1. In a new session,
   then continue with step 2 of the Interrupted run section for the other
   inflight tasks.

When the run also records a usage limit, the action of step 3 names that
limit. Then take the steps of the Usage limits section before any
relaunch.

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
`ultraclose.py status` names. The resumed session keeps that id. Each task
whose launch failed is still inflight, and no Workflow runs it. After the
resume, launch each object whose launch failed again, from its `script`
field. When your context no longer holds the object of such a task, run
`ultraclose.py args <ref>` for the task, and launch the object that it
prints. The background commands of the headless session stopped when it
ended, so start `ultraclose.py watch` again.

A headless run that starts with the flag does not fail this way:

```sh
claude -p "/aven-ultraclose 3" --allowedTools Workflow
```
