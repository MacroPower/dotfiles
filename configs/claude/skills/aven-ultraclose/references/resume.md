# Resume

## Interrupted run

After a usage limit, a model switch, or a new session, the Workflows and
the background commands of the earlier session do not run any more. Bring the run
back in this order:

1. Run `ultraclose.py status`.
2. Relaunch each inflight task with `ultraclose.py args <ref>`, and launch
   the object that it prints. The agents find the unfinished work in the
   worktree. A landing that ran `next` during the interruption set each
   task of its list to inflight. When you still hold that list, launch its
   objects and do not relaunch their tasks.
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
