# Resume

## Interrupted run

In a new session, run `aven-ultra review status`. Then take the steps of the
Rules and past calls section, even when no task is inflight. They do not
start an agent, so take them during a usage limit and with an expired login
as well.

When `status` printed an `expired login` line, next take the steps of the
Expired login section. When it printed a `usage limit` line, check the limit
next, as the Usage limits section says.

The agents of an earlier session do not run any more. So run
`aven-ultra review step <ref>` for each inflight task, without an output file.
When the agent of the task wrote its result before it stopped, the command
takes the result. Otherwise it prints the same agent again. Start the agent
of each `AGENT` line.

Skip each task whose agent `next` printed in this session, because that
agent runs already. When `step` says that the launch
cannot continue, run the `aven-ultra review relaunch` command that it names.

Then run `aven-ultra review status` again, take its `ACTION` line, and
continue the loop.

When the run is paused, continue the inflight tasks as well, because their
reviews started before the pause. When the user already asked to continue
the run, run `aven-ultra review resume` after these steps, and take its
action.

## Rules and past calls

Tasks can land between two sessions of a run, so the `rules.md` of the run
can name commands and files that the repository no longer holds. The database
of past tool calls does not hold the calls after its last load. Every agent
reads `rules.md` and can query the database. So take these steps before the
first `aven-ultra review step` or `aven-ultra review next` of the new
session:

1. Read `rules.md` in the run directory, and compare it with the sources
   that steps 1 and 3 of `setup.md` name. Rewrite each rule that is false,
   such as a test command that names a deleted file. Add each rule that step
   3 asks for and that the file does not hold.
2. Run `claude-audit` in a Bash call with `run_in_background: true`, and
   wait for its completion notification.

## Usage limits

Claude Code ends an agent that reaches a usage limit with an error such as
`You've hit your weekly limit`. `step` finds that error in the transcript
of the agent, and it records the limit. The task remains inflight, and its
review waits for the same agent, so no finished work is lost. The stop does
not count as an error of the task. `status` prints the limit in the
`usage limit` line. `next` does not start a task, and `step` does not print
an agent.

Take these steps:

1. Do not start an agent. Run `step` for each other agent that ends.
2. Tell the user the text of the limit, which often names the time of the
   reset. To continue without the user, start one background command that
   sleeps until a few minutes after that time. Then end the turn.
3. After the reset, start one agent with the prompt `Do not use a tool.
   Reply with the word ok.` Run it on the model that the `usage limit` line
   names, such as with the `model` value `fable` for `claude-fable-5-2`. A
   limit can cover one model only, so an agent on another model does not
   check it.
4. When the agent replies, run `aven-ultra review next --usage-reset`, and
   take its action. The command prints the agent of each task that the
   limit stopped. In a new session, the action also names each other
   inflight task, and you continue those as the Interrupted run section
   says.
5. When the limit stops the agent as well, go back to step 2.

## Expired login

When the login of Claude Code expires, each running agent ends with an
error such as `Login expired`. `step` finds that error as it finds a usage
limit, and it records the expired login. The review waits for the same
agent, and the stop does not count as an error of the task. `status` prints
the login in the `expired login` line. `next` does not start a task, and
`step` does not print an agent.

`step` does not recognize every error text of an expired login. For
example, it misses `Login expired · Run /login to sign in again, or
re-authenticate your Anthropic profile`. After such an error, `step` prints
the retry of the agent, and the run does not record the login. When a
notification names such an error, do not start the retry. Ask the user to
run `/login`. After the user signs in, run `aven-ultra review step <ref>`
without an output file, and start the agent that it prints.

The login does not renew itself, and an agent that starts before the user
signs in fails the same way. Take these steps:

1. Do not start an agent. Run `step` for each other agent that ends.
2. Ask the user to run `/login`, and end the turn. When the user already
   signed in after the error, skip this step.
3. After the user signs in, run `aven-ultra review next --signed-in`, and take
   its action. The command prints the agent of each task that the login
   stopped. In a new session, the action also names each other inflight
   task.

When `status` also prints a `usage limit` line, the action of step 3 names
that limit. Then take the steps of the Usage limits section.

## Refused agents

The Agent tool refuses an agent in these cases. The task remains inflight,
and `aven-ultra review step <ref>` prints its `AGENT` line again:

- **`Concurrent subagent limit reached`:** the session runs as many
  subagents as `CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS` allows. The agents
  that an `aven-worker` agent starts count toward that number. Start the
  agent after another agent ends. When the limit of the run is higher than
  that number, lower it with `aven-ultra review config --limit <N>`.
- **An unknown agent type `aven-worker`:** the session started before the
  home-manager switch that installed the agent. Ask the user to start a new
  session, and continue the run there.

## Headless sessions

A session that `claude -p` starts waits for its subagents, but it stops them
10 minutes after its last turn. Set `CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS`
to 0 in the environment of the command to remove that limit:

```sh
CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS=0 claude -p "/aven-ultrareview 3"
```

No one answers a question in such a session, so end the turn with a report
when only questions remain.
