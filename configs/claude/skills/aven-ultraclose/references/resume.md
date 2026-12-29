# Resume

## Interrupted run

In a new session, the agents and the background commands of the earlier
session do not run any more. Bring the run back in this order:

1. Run `aven-ultra close status`. When it prints a `usage limit` line or an
   `expired login` line, take steps 3 to 5 first, because they do not start
   an agent. Then take the steps of the Expired login section for an
   `expired login` line, and the steps of the Usage limits section for a
   `usage limit` line. Those steps lead back to step 2.
2. Run `aven-ultra close step <ref>` for each inflight task, without an
   output file. When the agent of the task wrote its result before it
   stopped, the command takes the result. Otherwise it prints the object of
   the same agent again, and that agent finds the unfinished work in the
   worktree. Take the action of each command. Skip each task whose agent
   `next` printed in this session, because that agent runs already.

   When `step` says that the launch cannot continue, run the
   `aven-ultra close args` command that it names. A task that `init` moved
   from another run always needs that command.
3. Land each approved task again. When the earlier session still runs a
   landing, wait for its result first.
4. For each `proposed` line that waits for a push, take the steps of
   `pull-requests.md` with that branch as `head`. The earlier session might
   have opened the pull request before it ended. When the remote holds an
   open pull request of that branch, record it with
   `aven-ultra close opened <ref> <url>` instead. When a `proposed` line
   gives other steps, take those steps.
5. Start `aven-ultra close watch` again in a background Bash call.
6. Fit the run to the arguments, as the Fit to the arguments section
   says, and continue the loop.

## Fit to the arguments

A run that you continue carries the config and the `rules.md` of the tasks
that it started with. List the tasks that the run does not hold with
`aven-ultra close untriaged`, and fit the run to them and to the arguments
with `aven-ultra close config`:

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
`You've hit your weekly limit`. `step` finds that error in the transcript
of the agent, and it records the limit. The task remains inflight, and it
waits for the same agent. `status` prints the limit in the `usage limit`
line. `next` and the landings do not start a task, `step` does not print
an agent, and `args` refuses each relaunch.

Take these steps:

1. Do not start an agent. Run `step` for each other agent that ends, and
   take the action of each result, because a landing does not start an
   agent. Leave each relaunch with `aven-ultra close args` that such an
   action names until step 4, and record its full command in `notes.md`.
2. Tell the user the text of the limit, which often names the time of the
   reset. To continue without the user, start one background command that
   sleeps until a few minutes after that time. Then end the turn.
3. After the reset, start one agent with the prompt `Do not use a tool.
   Reply with the word ok.` Run it on the model that the `usage limit` line
   names, such as with the `model` value `fable` for `claude-fable-5-2`. A
   limit can cover one model only, so an agent on another model does not
   check it.
4. When the agent replies, run `aven-ultra close next --usage-reset`, and
   start the agents that it prints. They include the agent of each task that
   the limit stopped. Then run each relaunch that you recorded in step 1. In
   a new session, then continue with step 2 of the Interrupted run section
   for the other inflight tasks.
5. When the limit stops the agent as well, go back to step 2.

When the user moves the run to another model instead, set the model with
`aven-ultra close config --model`. Then take steps 3 and 4 with an agent on
that model.

## Expired login

When the login of Claude Code expires, each running agent ends with an
error such as `Login expired`. `step` finds that error as it finds a usage
limit, and it records the expired login. The task remains inflight, and it
waits for the same agent. `status` prints the error in the `expired login`
line. `next` and the landings do not start a task, `step` does not print an
agent, and `args` refuses each relaunch.

`step` does not recognize every error text of an expired login. For
example, it misses `Login expired · Run /login to sign in again, or
re-authenticate your Anthropic profile`. After such an error, `step` prints
the retry of the agent, and the run does not record the login. When a
notification names such an error, do not start the retry. Ask the user to
run `/login`. After the user signs in, run `aven-ultra close step <ref>`
without an output file, and start the agent that it prints.

The login does not renew itself, and an agent that starts before the user
signs in fails the same way. Take these steps:

1. Do not start an agent. Run `step` for each other agent that ends, and
   take the action of each result. Leave each relaunch with
   `aven-ultra close args` that such an action names until step 3, and
   record its full command in `notes.md`.
2. Ask the user to run `/login`, and end the turn. When the user already
   signed in after the error, skip this step.
3. After the user signs in, run `aven-ultra close next --signed-in`, and
   start the agents that it prints. Then run each relaunch that you recorded
   in step 1. In a new session, then continue with step 2 of the Interrupted
   run section for the other inflight tasks.

When the run also records a usage limit, the action of step 3 names that
limit. Then take the steps of the Usage limits section before any
relaunch.

## Refused agents

The Agent tool refuses an agent in these cases. The task remains inflight,
and `aven-ultra close step <ref>` prints its object again:

- **`Concurrent subagent limit reached`:** the session runs as many
  subagents as `CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS` allows. The agents
  that an `aven-worker` agent starts count toward that number. Start the
  agent after another agent ends. When the limit of the run is higher than
  that number, lower it with `aven-ultra close config --limit <N>`.
- **An unknown agent type `aven-worker`:** the session started before the
  home-manager switch that installed the agent. Ask the user to start a new
  session, and continue the run there.

## Headless sessions

A session that `claude -p` starts waits for its subagents, but it stops them
10 minutes after its last turn. A background command of the session lifts
that limit while it runs. So start `aven-ultra close watch` before the first
agent, and start it again whenever it exits. No one answers a question in
such a session, so end the turn with a report when a step needs the user.
