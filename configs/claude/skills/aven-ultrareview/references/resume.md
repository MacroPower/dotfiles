# Resume

## Interrupted run

After a usage limit, a model switch, or a new session, run
`ultrareview.py status`. The Workflows of an earlier session do not run
any more. Relaunch each inflight task with
`ultrareview.py relaunch <ref>`, and launch the script of the `LAUNCH`
line that it prints, as the Loop section of `SKILL.md` says. The agents
find the earlier rounds in `history.md`.

Then take the `ACTION` line of `status`, and continue the loop.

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
