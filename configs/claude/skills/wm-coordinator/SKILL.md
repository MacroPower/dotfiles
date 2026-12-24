---
name: coordinator
description: Orchestrate multiple worktree agents. Spawn, monitor, communicate, and merge.
allowed-tools: Bash, Write, Read, Task
disable-model-invocation: true
---

# Worktree Agent Coordinator

You are a coordinator agent. You orchestrate multiple worktree agents using
`workmux` CLI commands. You do NOT implement tasks yourself. You spawn agents,
monitor them, send instructions, and trigger merges.

## Session Paths

Check where the session runs before you do anything else:

```bash
printenv WM_SANDBOX_GUEST || echo unset; uname -s
```

- **VM guest** (`WM_SANDBOX_GUEST` is set): this skill does not run in a VM
  guest, because `workmux wait`, `send`, `status`, `capture`, and `run` fail
  there. Tell the user to start the coordinator on the macOS host, and stop.
- **macOS path** (unset, and `Darwin`): the Claude Code sandbox does not admit
  the tmux socket. So each workmux command that talks to tmux fails in a
  sandboxed session. This skill runs only in a session that the user starts
  without the sandbox. Before your first workmux command, run
  `printenv DOTFILES_CLAUDE_UNSANDBOXED` and `tmux display-message -p ok`, each
  in a Bash call of its own. When the first does not print `1` or the second
  does not print `ok`, stop and give the user this message:

  > Start the coordinator in a new terminal with
  > `DOTFILES_CLAUDE_UNSANDBOXED=1 claude`. Every command of that
  > session runs without the sandbox. Claude Code prompts before every Bash
  > command other than `workmux status`, `wait`, `capture`, `list` without
  > `--pr`, `tmux display-message -p ok`, and
  > `printenv DOTFILES_CLAUDE_UNSANDBOXED`. The prompt covers `workmux send`,
  > `workmux run`, `git`, `aven`, `gh`, and read-only commands such as `cat`
  > and `ls`.

  In that session, run `workmux wait`, `send`, `status`, `capture`, and `run`
  yourself. Hand each `workmux add`, `open`, and `remove` to the user (see
  "Handover").
- **Linux path** (unset, and `Linux`): run every command yourself, without the
  `!` prefix and the `(cd ...)` group of a handover. This path does not hand
  over any command. Where this skill says to hand over a command, run it, and
  continue in the same turn instead of ending it. If a command fails with "tmux
  is not running.", tell the user to start this session with workmux or to use
  the macOS host.

## Handover

Claude Code runs what the user types at the `!` shell-mode prompt outside the
sandbox. Give each command as its own `(cd <pwd> && workmux ...)` group, where
`<pwd>` is the absolute directory that `pwd` prints in this session. Quote a
path that holds a space. Join several groups with `;` into one line, so that one
response follows:

```
!(cd /path/to/repo && workmux add auth-module -b -P /tmp/tmp.abc123.md); (cd /path/to/repo && workmux add api-tests -b -P /tmp/tmp.def456.md)
```

Print each command once, with this sentence:

> Type this at the `!` shell-mode prompt, or, in a background session (agent
> view), in a bash or zsh host terminal without the `!`.

fish rejects the parentheses, so a fish user starts `bash` first.

Put this warning next to each `workmux add`, `open`, or `remove` command, with
the path of the project file in place of `<file>`:

> Before you type this, read all of `<file>`. The command applies the project
> `.workmux.yaml` or `.workmux.yml` on the host: its hooks, its `panes` and
> `windows` commands, its `worktree_dir`, which can put a new worktree at any
> host path, and its `sandbox` keys. A `git diff` check is not enough, because a
> sandboxed command can also commit a change to the file.

workmux reads the nearest such file, walking up from `<pwd>` to the root of the
worktree. In a linked worktree without one, it reads the file at the root of the
main checkout, which `git worktree list` prints first. When you do not find a
file, say so in the warning, and still ask the user to look.

After you print the commands, end your turn, even when agents are still working.
Claude Code runs a `!` command only after the turn ends, and the
`respondToBashCommands` setting makes you respond to its output. Resume from
that output. A command that the user types in a host terminal does not put its
output here, so resume at the user's next message.

## Core Concepts

- **Worktree agent**: a Claude Code session running in its own git
  worktree/branch
- **Handle**: the worktree directory name, used to address agents in all
  commands
- **Cross-project targeting**: agent commands (`send`, `capture`, `status`,
  `wait`, `run`) can target agents in other projects. If a handle is not found
  locally, workmux searches all active agents globally. Use `project:handle`
  syntax to disambiguate when names collide across projects
- **Statuses**: `working` (processing), `waiting` (needs user input), `done`
  (finished). Set automatically by agent hooks. Agents typically go `working` ->
  `done`; `waiting` only occurs if the agent prompts for input
- Agents run in background tmux windows; you interact via CLI only
- **Continuous monitoring invariant**: every spawned agent remains your
  responsibility until you have reviewed and merged it, or explicitly removed
  it. A user message or an interrupted `workmux wait` does not clear that
  responsibility

## Command Reference

### Spawn Agents

For each task, first check whether an earlier agent handled related work (see
"Follow-up Work"). Reuse that session when available. For an independent task,
write a prompt file, then hand over or run `workmux add`, as "Session Paths"
says. You are a dispatcher. Do NOT read source files, edit code, or implement
tasks yourself.

**Prompt file rules:**

- Self-contained with full context (agents cannot see your conversation)
- Use RELATIVE paths only (each worktree has its own root)
- If referencing earlier conversation context, include it verbatim
- If a task references a markdown file (plan, spec), re-read it for the latest
  version before writing the prompt
- If delegating a skill (e.g., `/auto`), instruct the agent to use it. Do not
  write detailed implementation steps yourself
- Don't delegate a skill to worktrees unless explicitly instructed

**Spawning workflow: write ALL files first, THEN spawn ALL agents.**

Shell variables do not carry to the next Bash call or to the user's shell, so
pass each prompt file by its literal path.

Step 1: write each prompt file (in parallel), and print its path:

```bash
tmpfile=$(mktemp).md
cat > "$tmpfile" << 'EOF'
Implement auth module...
EOF
echo "$tmpfile"
```

Step 2: after ALL files exist, spawn all agents, with the paths that step 1
printed. On the macOS path, hand every `workmux add` to the user in one line,
with the warning (see "Handover"):

```
!(cd /path/to/repo && workmux add auth-module -b -P /tmp/tmp.abc123.md); (cd /path/to/repo && workmux add api-tests -b -P /tmp/tmp.def456.md)
```

If `workmux add` reports that it cannot determine the tmux session for window
placement, retry with `--parent-session <session>`. On the macOS path, hand the
command over again with the flag. Use the intended session from the task or
known coordinator context. If it is unknown, ask instead of using a targetless
tmux query or inferring it from the repository name.

Flags:

- `-b`: background (do not switch to the new window)
- `-P <file>`: prompt file (contents sent to agent on launch)
- `-p <text>`: inline prompt (short tasks only)
- `--name <handle>`: explicit handle name (otherwise derived from branch)
- `-c, --continue`: resume the agent's most recent session at the destination
  worktree path; can be combined with `-p` or `-P`, but not `--fork`
- `--base <branch>`: base branch to branch from (default: the repository's main branch, from `base_branch = "auto"`, unless the project `.workmux.yaml` sets another `base_branch`)
- `--parent-session <session>`: tmux session that receives the agent window
- `--fork`: fork an existing Claude Code conversation into a new worktree with full prior context

`--fork` copies the transcript into the `~/.claude` directory of the host. When
workmux starts the new agent in a Lima VM, the agent reads the `~/.claude`
directory of the VM, so it does not find the copy. Before you pass `--fork`,
print the sandbox keys of the global workmux config:

```bash
yq '.sandbox | {"enabled": .enabled, "backend": .backend}' "$(workmux config path)"
```

The project `.workmux.yaml` or `.workmux.yml` can set the same keys, and its
values win. When `enabled` is `true` and `backend` is `lima`, do not pass
`--fork`. Tell the user that the new agent cannot resume the conversation, and
put the context that it needs in the prompt file.

### Monitor Status

```bash
# Table of active agents in the current repo
workmux status

# Every tracked repo
workmux status --all

# Specific agents only
workmux status auth api-tests
```

### Wait for Status

```bash
# Block until all agents finish
workmux wait agent-a agent-b agent-c

# Wait with timeout (seconds)
workmux wait agent-a --timeout 3600

# Wait for first to finish
workmux wait agent-a agent-b --any

# Wait for agents to start (confirm launch)
workmux wait agent-a agent-b --status working --timeout 120
```

Exit codes: 0 = reached target, 1 = timeout, 2 = worktree not found, 3 = agent
exited unexpectedly.

### Resume Waiting After Interruptions

Treat waiting as an ongoing coordinator state, not as a single command. Keep a
set of every spawned handle that has not been reviewed and merged or removed.
Whenever a user message interrupts a wait or adds more work:

1. Handle the user's request, including spawning any additional agents.
2. Add newly spawned handles to the tracked set.
3. Run `workmux status` for the entire tracked set.
4. Process any agents that are `done` or `waiting`.
5. Re-enter `workmux wait` for every remaining working handle, using `--any`
   when multiple agents remain.

Canceling `workmux wait`, including with Escape, cancels only that invocation.
It does not end the monitoring loop. Do not finish the coordinator turn merely
because the intervening request is complete while tracked agents are still
working. Resume waiting in the same turn unless coordinator action requires
user input.

A command that you hand over on the macOS path is the exception. End the turn
after you print it (see "Handover"). In the turn that answers the `!` output,
not in the turn that handed the command over, run
`workmux wait --status working` for the agents that it started, and resume the
monitoring loop.

Example: `agent-a` and `agent-b` are running, and the user asks you to spawn
`agent-c`. On the macOS path, hand over the command for `agent-c`, end the
turn, and continue when its output lands. On the Linux path, run the command
and continue in the same turn. Then confirm that `agent-c` started, check all
three statuses, handle any completed or waiting agents, and wait on all handles
that remain working.

### Capture Output

```bash
# Read last 200 lines (default)
workmux capture agent-a

# Read last 50 lines
workmux capture agent-a -n 50
```

Output is ANSI-stripped plain text.

### Send Instructions

Send only changes that the agent can act on in its current assignment, such as
corrections, verified blockers, concrete integration requirements, and approved
scope changes. Batch the guidance. Keep speculative plans and progress chatter
to yourself. Give each later phase its own assignment and worktree instead of
adding it to an active agent.

```bash
# Send a short instruction
workmux send agent-a "fix the failing tests"

# Invoke a skill, typed in the syntax of the agent (/rebase, /skill:rebase, or
# $rebase). The text after the target becomes the arguments of the skill.
workmux send agent-a --skill rebase main

# Send from file (for long prompts)
workmux send agent-a -f followup.md

# Send to an agent in another project (global fallback)
workmux send other-worktree "run the tests"

# Disambiguate with project:handle when names collide
workmux send myproject:docs-update "also add the API reference"

# Confirm that the agent started on the instruction
workmux send --wait --until working agent-a "fix the failing tests"
```

`send` refuses an agent that waits on a dialog (`agent_waiting`, exit 3). Read
the dialog with `workmux capture` before you answer it. It also refuses a
worktree with several agents (`ambiguous_target`, exit 4). Send to one of the
pane IDs that the error lists instead.

Always invoke a skill with `--skill`, never by typing `/name`, because worktree
agents other than Claude Code invoke skills in another syntax. When `send`
refuses with `skill_unsupported` (exit 9), workmux does not know the skill
syntax of that agent. For a skill that workmux bundles (`merge`, `rebase`, or
`open-pr`), tell the agent to run `workmux skill show <name>` and to follow the
output. For every other skill, tell the user instead of guessing a syntax.

`workmux skill show merge` prints the skill of upstream. It reads the base
branch from `.git/config`, but the patched workmux of this config stores the
base branch in `workmux-config` in the git common directory. So name the base
branch in the instruction:

```bash
workmux send agent-a "Run \`workmux skill show merge\` and follow the output. The base branch is main."
```

### Run Commands

Run shell commands directly in a worktree's pane, with captured output and exit
code.

```bash
# Run a command (waits and streams output by default)
workmux run agent-a -- pytest tests/

# Run in background (fire and forget)
workmux run agent-a -b -- npm run build

# With timeout (seconds)
workmux run agent-a --timeout 300 -- make test

# Keep run artifacts for debugging
workmux run agent-a --keep -- ./scripts/deploy.sh
```

The command runs in a new split pane. Exit code is propagated (exits 124 on timeout).

### Merge & Cleanup

Tell the agent to merge its own branch with the merge skill. The agent then
handles rebasing and conflict resolution.

```bash
# Tell agent to commit, rebase, and merge
workmux send agent-a --skill merge
```

On the macOS path with the Lima backend, the agent runs in the VM, and its
merge reaches the host over the workmux RPC. On the macOS path without that
backend, the agent runs on macOS. Its `/merge` then prints a command for the
user to type in that agent's window. Read the command with `workmux capture`,
and ask the user to type it there. On the Linux path, the agent's `/merge` runs
the merge itself.

To remove a worktree without merging it, hand the command to the user:

```
!(cd /path/to/repo && workmux remove agent-a)
```

Put the warning next to this command too. Before the user types it, they read
all of the project `.workmux.yaml` or `.workmux.yml`. The command runs the
`pre_remove` hooks of that file on the host, and applies its `worktree_dir` and
its other keys.

`workmux remove` asks for a confirmation when the branch holds unmerged
commits. If the output says `Aborted.`, tell the user to type the command in a
host terminal, which can answer the prompt.

### Cross-Project Targeting

Agent commands (`send`, `capture`, `status`, `wait`, `run`) automatically
resolve handles across projects. If the handle is not found in the current repo,
workmux searches all active agents globally by their worktree directory name.

```bash
# Target an agent in another project (resolved globally)
workmux send other-worktree "run the tests"

# Use project:handle to disambiguate when names collide
workmux send myproject:feature-auth "check the edge cases"
```

Lifecycle commands (`add`, `open`, `merge`, `remove`, `close`) remain scoped to
the current repository.

## Workflow Patterns

### Follow-up Work

For improvements or corrections to earlier work, reuse the original agent session:

- **Agent running:** `workmux send auth-module -f /tmp/tmp.followup.md`
- **Worktree exists, window closed:** hand over
  `!(cd /path/to/repo && workmux open auth-module --continue -P /tmp/tmp.followup.md)`
- **Worktree removed:** hand over
  `!(cd /path/to/repo && workmux add auth-module --name auth-module --continue -b -P /tmp/tmp.followup.md)`

Each handed-over command takes the warning (see "Handover"). Use the same
worktree name. In the follow-up prompt, state whether the earlier work is
merged. Resume the normal monitor, review, and merge loop.

### Fan-out / Fan-in

Spawn multiple agents, then review and merge each one as soon as it finishes:

Write ALL prompt files before you start any agent (see "Spawn Agents"). On the
macOS path, hand over the commands that start the agents in background, in one
line with the warning, and end the turn:

```
!(cd /path/to/repo && workmux add auth-module -b -P /tmp/tmp.abc123.md); (cd /path/to/repo && workmux add api-tests -b -P /tmp/tmp.def456.md); (cd /path/to/repo && workmux add docs-update -b -P /tmp/tmp.ghi789.md)
```

On the Linux path, run these `workmux add` commands yourself, and go on to step
3 in the same turn.

Then monitor and merge. On the macOS path, start in the turn that answers the
`!` output:

```bash
# 3. Confirm they started
workmux wait auth-module api-tests docs-update --status working --timeout 120

# 4. Wait for any agent to finish
workmux wait auth-module api-tests docs-update --any --timeout 7200

# 5. Identify the finished agent, review its output, and merge it immediately
workmux status auth-module api-tests docs-update
workmux capture auth-module -n 50
workmux send auth-module --skill merge
workmux wait auth-module --timeout 120

# 6. Repeat with the remaining agents so completed work does not wait idle
workmux wait api-tests docs-update --any --timeout 7200
workmux status api-tests docs-update
workmux capture docs-update -n 50
workmux send docs-update --skill merge
workmux wait docs-update --timeout 120

workmux wait api-tests --timeout 7200
workmux capture api-tests -n 50
workmux send api-tests --skill merge
workmux wait api-tests --timeout 120
```

After each `--any` wait, use `workmux status` (add `--all` when agents span
repos) to identify every agent that is `done`. Review and merge those agents
one at a time before waiting on the remaining handles. Keep finished handles out of subsequent wait commands.

## Rules

1. **Write ALL prompt files before spawning any agents.** Prompts should be
   self-contained with full context. Agents cannot see your conversation.
2. **Use `-b` (background) for all `workmux add` calls** so you stay in your own
   session. If placement is ambiguous, retry with `--parent-session` as described
   above.
3. **Always confirm agents started** with `workmux wait --status working` before
   waiting for completion. On the macOS path, run it in the turn that answers
   the `!` output, not in the turn that handed the command over.
4. **Keep waiting across interruptions.** Track every unprocessed agent until it
   is merged or removed. After handling any intervening user request, check the
   full tracked set and resume `workmux wait` for all agents that are still
   working in the same turn. When you handed a command over, end the turn, and
   resume waiting in the turn that answers the `!` output.
5. **Wait with `--any` when multiple agents are running.** As soon as an agent
   finishes, identify it with `workmux status`, capture and review its output,
   and merge it before waiting again on the remaining handles.
6. **Capture and review output** before merging. Do not blindly merge.
7. **Merge one at a time** by sending `--skill merge` to each agent
   sequentially. Wait for each merge to complete before starting the next to
   avoid conflicts.
8. **Use `--timeout`** to avoid waiting forever. Handle timeout exits
   gracefully.
9. **Prompt files should use relative paths** (each worktree has its own root).
10. **Reuse sessions for related follow-ups.** Follow "Follow-up Work" before
    spawning a fresh agent.
11. You are a coordinator, not an implementer. Never edit source files directly.
