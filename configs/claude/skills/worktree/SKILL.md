---
name: worktree
description: Launch one or more tasks in new git worktrees using workmux.
allowed-tools: Bash, Write
---

Launch one or more tasks in new git worktrees using workmux.

Tasks: $ARGUMENTS

## You are a relay, not an author

The worktree agent has the same tools you do — Read, Grep, Glob, Bash, the
Explore subagent. It will plan and implement. Your job is to relay the user's
intent and any context already established in this conversation, then get out
of the way.

If you invent details the user didn't give you — file paths, function names,
a proposed approach, what to change — the worktree agent treats them as
ground truth and builds on top of fabricated context. Anything you write that
isn't grounded in the user's message, this conversation, or a file you just
re-read is a hallucination the agent commits to.

## Size the prompt to the context that exists

The prompt's length should track the context the worktree agent
inherits, not how thorough you'd like to sound.

**Cold-start tasks** (user's request stands alone, no relevant prior
conversation): relay the task in the user's framing, plus pointers to
anything authoritative — spec file paths, PR numbers, issue links. That's
it. The agent explores from there.

**Tasks built on this conversation**: the agent does not see this
conversation. The user signals these tasks with requests such as
"do option 2", "use the approach we discussed", or "apply the plan we just
drafted". Summarize the decisions that actually matter for the task — what
was chosen, what was ruled out, any constraints the user named — and include
that in the prompt. Stick to things that were actually said; don't fill gaps
with plausible-sounding extras.

`--fork` copies the entire conversation into the new worktree, which
bloats the agent's context with everything you discussed, including
tangents and dead ends. Reach for it only when the discussion is dense
enough that a faithful summary would be nearly as long, or when the user
explicitly asks to fork.

**Tasks pointing at a file** (plan, spec, notes): re-read the file so any
recent edits are reflected, then cite the relative path in the prompt.
Don't paraphrase the file's contents — point at it.

## Keep out of the prompt

- File paths, function names, module names the user didn't mention and that
  don't appear in a file you just re-read.
- A step-by-step implementation plan, unless the user gave one. The agent
  plans its own work.
- Your guess at what they "probably mean." If you're guessing, relay
  as-is and let the agent ask or explore.
- Generic preamble ("This is an important task...", "Be careful to...",
  "Make sure to think carefully...").

## Don't explore the codebase

Reading, grepping, or spawning Explore from the dispatcher seat is wasted
work — the agent redoes it with proper context. Skip it.

The only file to read is a markdown file the user explicitly referenced
(plan, spec, notes), and only to confirm its current content before citing
the path. Even then, cite the path; don't copy the contents into the prompt.

If the user's message is too thin to write even a faithful relay, relay it
as-is. The agent can ask follow-up questions or explore. Don't paper over
thinness by guessing.

## Skill delegation

If the user references a skill (such as `/auto` or `/plan-review`), instruct
the agent to use that skill rather than writing out manual steps. Pass
through any flags the user gave.

Example prompt body:

```
[Task in the user's framing]

Use the skill: /skill-name [flags] [task]
```

## Per-task steps

For each task:

1. Generate a short, descriptive worktree name (2-4 words, kebab-case).
2. Write the prompt to a temp file.
3. Run `workmux add <worktree-name> -b -P <temp-file>`, or hand it to the
   user, as "Session Paths" says.

Use relative paths for files inside the repository, since each worktree has
its own root. Keep user-provided attachment paths verbatim, including absolute
paths to screenshots or other files outside the repository, and tell the agent
to inspect them.

## Flags

On the VM path, a command with `--agent` is host-only, and `--fork` does not
work (see "Host-Only Flags"). `--fork` also does not work when workmux starts
the new agent in a Lima VM (see "Lima Agents").

**`-a <model>` / `--agent <model>`**: Select the agent for the worktree. Remove
this flag and its value from the task description, and pass them to every
`workmux add` command as `--agent <model>`. This flag configures workmux and must
not appear in the implementation prompt.

For example, `/worktree -a gemini implement feature X` runs:

```bash
workmux add feature-x -b -P <prompt-file> --agent gemini
```

**`--merge`**: When passed, add instruction to use `/merge` skill at the end to
commit, rebase, and merge the branch.

```
...
Then use the /merge skill to commit, rebase, and merge the branch.
```

Only instruct worktree agent to `/merge` if explicitly requested by user in
task.

**`--fork`**: When passed, add `--fork` to the `workmux add` command. This copies
the current conversation into the new worktree so the agent resumes with full
context of what was discussed. Useful when the current conversation has built up
context that the new worktree agent needs. On the VM path, do not add it, and
follow "Host-Only Flags" instead. On the other paths, check the sandbox of
workmux first (see "Lima Agents").

## Workflow

Write ALL temp files first, THEN run all workmux commands.

**IMPORTANT:** Run `workmux add` from the CURRENT directory. Do NOT `cd` to the
main repo or any other directory. The current directory picks the repository
and its `.workmux.yaml`, and inside a sandbox guest the guest's own worktree
does. The new worktree branches from that repository's main branch, not from
the branch checked out here. A `base_branch` in that `.workmux.yaml` overrides
this default.

The one exception to the `cd` rule is the `(cd <pwd> && ...)` group of a command
that you hand to the user. It runs the command in the same directory.

If `workmux add` reports that it cannot determine the tmux session for window
placement (tool invocations can run without `$TMUX_PANE`), retry with
`--parent-session <session>`, using the session already known from this
conversation. If no session is known, ask the user instead of guessing. This
retry is host-only, because a VM guest rejects `--parent-session`. On the macOS
path, hand the command over again with the flag.

### Session Paths

Check where the session runs before you write any prompt file:

```bash
printenv WM_SANDBOX_GUEST || echo unset; uname -s
```

- **VM path** (`WM_SANDBOX_GUEST` is set): workmux started this session in a
  sandbox VM. Run `workmux add` yourself. It reaches the host over the workmux
  RPC.
- **macOS path** (unset, and `Darwin`): the Claude Code sandbox stops
  `workmux add` from creating a worktree. Hand each command to the user (see
  "Handover").
- **Linux path** (unset, and `Linux`): run `workmux add` yourself. If it fails
  with "tmux is not running.", tell the user to start this session with workmux
  or to use the macOS host.

### Host-Only Flags

In a VM guest, `workmux add` rejects flags such as `--agent`, `--fork`,
`--parent-session`, `--name`, `--base`, and `--continue`. On the VM path, never
run a command with one of them.

Do not hand over `--fork` either. The guest keeps its transcript in the VM, so
`--fork` on the host copies a different conversation or fails. Tell the user
that the new agent cannot resume this conversation. Then dispatch without
`--fork`, and summarize the conversation in the prompt.

Hand a command with any other rejected flag to the user to type in a host
terminal (see "Handover"). The host cannot read the guest's temporary files, so
write the prompt file of such a command into the git common directory:

```bash
tmpfile=$(mktemp -p "$(git rev-parse --path-format=absolute --git-common-dir)" wm-prompt-XXXXXX.md)
cat > "$tmpfile" << 'EOF'
[Prompt content]
EOF
echo "$tmpfile"
```

### Lima Agents

`--fork` copies the transcript of this session into the `~/.claude` directory
of the host. When workmux starts the new agent in a Lima VM, the agent reads the
`~/.claude` directory of the VM, so it does not find the copy. Before you add
`--fork` on the macOS or Linux path, print the sandbox keys of the global
workmux config:

```bash
yq '.sandbox | {"enabled": .enabled, "backend": .backend}' "$(workmux config path)"
```

The project `.workmux.yaml` or `.workmux.yml` can set the same keys, and its
values win. When `enabled` is `true` and `backend` is `lima`, do not add
`--fork`. Tell the user that the new agent cannot resume this conversation.
Then dispatch without `--fork`, and summarize the conversation in the prompt.

### Steps

Step 1 - Write all prompt files (in parallel):

```bash
tmpfile=$(mktemp).md
cat > "$tmpfile" << 'EOF'
[Prompt content]
EOF
echo "$tmpfile"
```

Step 2 - After ALL files are written, dispatch them as "Session Paths" says. On
the VM and Linux paths, run the workmux commands (in parallel), except the
host-only commands of the VM path:

```bash
workmux add feature-x -b -P /tmp/tmp.abc123.md
workmux add feature-y -b -P /tmp/tmp.def456.md
```

On the macOS path, do not run them. Hand them to the user (see "Handover").

After creating the worktrees, inform the user which branches were created.

**Remember:** Your task is COMPLETE when you have reported the created
worktrees. Do NOT implement anything yourself.

### Handover

Give each command as its own `(cd <pwd> && workmux add ...)` group, where
`<pwd>` is the absolute directory that `pwd` prints in this session. Quote a
path that holds a space. Join several groups with `;` into one line, so that one
response follows. On the macOS path, put `!` before the line:

```
!(cd /path/to/repo && workmux add feature-x -b -P /tmp/tmp.abc123.md); (cd /path/to/repo && workmux add feature-y -b -P /tmp/tmp.def456.md)
```

Print each command once, with one sentence that says where to type it:

- macOS path: "Type this at the `!` shell-mode prompt, or, in a
  background session (agent view), in a bash or zsh host terminal without the
  `!`."
- VM path: "Type this in a host terminal that runs bash or zsh."

fish rejects the parentheses, so a fish user starts `bash` first.

Put this warning next to the commands, with the path of the project file in
place of `<file>`:

> Before you type this, read all of `<file>`. `workmux add` applies the project
> `.workmux.yaml` or `.workmux.yml` on the host: its hooks, its `panes` and
> `windows` commands, its `worktree_dir`, which can put the new worktree at any
> host path, and its `sandbox` keys. A `git diff` check is not enough, because a
> sandboxed command can also commit a change to the file.

workmux reads the nearest such file, walking up from `<pwd>` to the root of the
worktree. In a linked worktree without one, it reads the file at the root of the
main checkout, which `git worktree list` prints first. When you do not find a
file, say so in the warning, and still ask the user to look.

After you print the commands on the macOS path, end your turn. Claude Code runs
a `!` command only after the turn ends, and the `respondToBashCommands` setting
makes you respond to its output. Report the created branches from that output,
in that turn. Do not report them in the turn that hands the command over. A
command that the user types in a host terminal does not put its output here, so
wait for the user's next message.
