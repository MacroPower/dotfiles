---
name: workmux
description: Reference for the workmux CLI that manages git worktrees and
  tmux windows as isolated development environments. Use when the user
  mentions workmux, worktrees, or parallel agent workflows.
disable-model-invocation: true
---

# workmux

workmux manages git worktrees paired with tmux windows for parallel
development. Each worktree is an isolated workspace with its own branch,
terminal state, and AI agent.

**If the user asks you to create worktrees or dispatch tasks (e.g.,
"/workmux add ..."), you are a dispatcher.** Write prompt files, then run
the commands or hand them over, as "Session Paths" says. Do NOT explore,
read, or research the codebase first. Use context you already have. The
worktree agent does all the work.

## Key Concepts

- **Handle**: the worktree directory name, derived from the branch name
  (slugified). Used to identify worktrees in all commands
- **Worktree directory**: defaults to `<repo>/.worktrees/<handle>` inside
  the project root
- **Window prefix**: tmux windows are named `wm-<handle>` by default
  (configurable via `window_prefix`, which supports a `{project}`
  placeholder)
- **Agent status**: agents report status via hooks: working, waiting (needs
  input), done (finished)

## Session Paths

Before you run a command that creates, opens, merges, removes, renames, or
rebases a worktree, check where the session runs:

```bash
printenv WM_SANDBOX_GUEST || echo unset; uname -s
```

- **VM path** (`WM_SANDBOX_GUEST` is set): workmux started this session in a
  Lima VM. Run `workmux add`, `merge`, and `close` yourself, because they reach
  the host over the workmux RPC. The guest starts agents only in the
  repository of its own pane, and the host runs `add` and `merge` without
  hooks. Run `workmux rebase` yourself too, because it runs git in the VM.

  The host refuses `remove` and `rm`. The RPC does not carry `open` or
  `rename`, and a guest cannot rename the host's tmux window. `status`,
  `wait`, `send`, `capture`, and `run` fail because the VM has no tmux server.
  Give each of these, and each `add` with a flag that a guest rejects, to the
  user to type in a host terminal (see "Project config warning"). The host
  cannot read the guest's temporary files. So write the prompt file of such a
  command where the host can read it, such as in the git common directory.

  Do not hand over `add --fork`. The guest keeps its transcript in the VM, so
  `--fork` on the host copies a different conversation or fails. Tell the user
  that the new agent cannot resume this conversation. Then dispatch without
  `--fork`, and summarize the conversation in the prompt.
- **macOS path** (unset, and `Darwin`): the Claude Code sandbox stops workmux
  from changing a worktree, because Claude Code 2.1.323 and later make the
  `.git/worktrees` directory read-only to sandboxed commands. The sandbox also
  stops `open` from booting the Lima VM. Write the prompt files, then give the
  user each `add`, `open`, `merge`, `remove`, `rm`, `rename`, and `rebase`
  command to type at the `!` shell-mode prompt, which runs outside the sandbox
  (see "Project config warning").

  The sandbox does not admit the tmux socket. So each workmux command that
  talks to tmux, such as `list`, `status`, `wait`, `capture`, `send`, `run`,
  `open`, `close`, and `dashboard`, fails in a sandboxed session. Give the user
  each such command to type at the `!` prompt too, except `dashboard` and
  `wait`. The `!` prompt runs a command without a terminal, so `dashboard`
  cannot draw its interface there, and a `wait` holds the prompt until it ends.
  Give the user each `dashboard` and `wait` to type in a bash or zsh host
  terminal, without the `!`. To monitor and steer agents, the user starts the
  coordinator skill in a session without the sandbox, as that skill describes.

  Append `--no-hooks` to each `workmux merge` that you give the user, as in
  `workmux merge <branch> --rebase --notification --no-hooks`. The flag keeps
  the hooks of the project config from running on the host.
- **Linux path** (unset, and `Linux`): run the commands yourself. If one fails
  with "tmux is not running.", tell the user to start this session with workmux
  or to use the macOS host.

Hand over each command as its own `(cd <absolute directory> && workmux ...)`
group, and join several groups with `;` into one line. Quote a path that holds a
space. On the macOS path, put `!` before the line. In a background session
(agent view), `!` runs the line in the sandbox, so the user types the line
without the `!` in a host terminal. A host terminal must run bash or zsh,
because fish rejects the parentheses. End your turn after you print a `!` line,
because Claude Code runs it only after the turn ends.

The Bash tool and the `!` prompt cannot answer a confirmation. `rm --gone` and
`rm --all` ask for one unless `-f` is set, and `remove` asks when the branch
holds unmerged commits. On every path, give such a command to the user to type
in a bash or zsh host terminal, without the `!`.

### Project config warning

On the VM path and the macOS path, put this warning next to each `workmux add`,
`open`, `remove`, or `rm` command that you give the user, whether for the `!`
prompt or for a host terminal. That includes every such form under "Commands"
and each removal that asks for a confirmation. It also includes the `add` of
"Delegating tasks" and of "Cross-project worktree creation", and the
`rm --gone` cleanup of "Finishing work: PR-based". Replace `<file>` with the
path of the project file:

> Before you type this, read all of `<file>`. The command applies the project
> `.workmux.yaml` or `.workmux.yml` on the host: its `post_create`,
> `pre_merge`, and `pre_remove` hooks, its `agent`, `panes`, and `windows`
> commands, its `worktree_dir`, which can put a new worktree at any host path,
> and its `sandbox` keys, such as `sandbox.enabled` and `sandbox.target`. A
> `git diff` check is not enough, because a sandboxed command can also commit a
> change to the file.

workmux reads the nearest such file, walking up from the directory where the
typed command runs, the `<absolute directory>` of its group, to the root of
that worktree. In a linked worktree without one, it reads the file at the root
of the main checkout, which `git -C <absolute directory> worktree list` prints
first. `rm --gone`, `rm --all`, and a `remove` or `rm` with several names can
remove several worktrees. Such a command moves to the root of the main checkout
during its first removal, and loads the config again for each later one. So for
these forms, also name the file at the root of the main checkout.

The cross-project `workmux add` runs in `<project-path>`, so name the config
file of the target project, not the file of the repository of this session.
When one line holds commands for several directories, name the file of each.
When you do not find a file, say so in the warning, and still ask the user to
look.

## Commands

### Create a worktree

```bash
workmux add <branch-name>
```

Creates a git worktree, runs file operations and hooks, creates a tmux
window with configured pane layout, and switches to it.

Key flags. A VM guest rejects each flag marked "host only", and it also
rejects `--dry-run`, `--layout`, `--config`, `--mode`, `--session`, and
`--prompt-file-only`. It ignores `-o`, `--no-file-ops`, and `--no-pane-cmds`.

- `--pr <number|url>` (host only): checkout a GitHub pull request or GitLab merge request
  by number or full URL into a new worktree. The local branch defaults to the
  PR head branch name. Pass `<branch-name>` to override it, for example
  `workmux add --pr https://github.com/owner/repo/pull/123 custom-name`. Requires
  authenticated `gh` (GitHub) or `glab` 1.37.0 or newer (GitLab).
- `--forge <github|gitlab>` (host only): select the provider for a numeric `--pr`. Numbers
  resolve to GitLab when origin is on gitlab.com and to GitHub otherwise; pass
  `--forge gitlab` for self-hosted GitLab. Full URLs identify the provider.
- `-b, --background`: create without switching to it
- `-p <text>`: inline prompt for AI agent panes
- `-P <file>`: prompt from file
- `-e, --prompt-editor`: write prompt in $EDITOR
- `-A, --auto-name`: generate branch name from prompt via LLM
- `-a <agent>` (host only): override the agent (can specify multiple for multi-worktree)
- `-w, --with-changes` (host only): move uncommitted changes to the new worktree
- `--base <branch>` (host only): branch from a specific base
- `--name <name>` (host only): override the worktree handle
- `--target-name <name>` (host only): override the workmux-managed tmux window or session name
- `--parent-session <session>` (host only): put a window-mode target in this tmux session,
  creating the parent session when it does not exist
- `-o, --open-if-exists`: open existing worktree if it exists (idempotent)
- `-W, --wait` (host only): block until the tmux window is closed
- `-n, --count <N>` (host only): create N worktree instances
- `--foreach <matrix>` (host only): create worktrees from variable matrix
- `--fork` (host only): fork an existing Claude Code conversation into a new worktree, resuming with full context from a previous session (not with the Lima sandbox, see "Forks and Lima")
- `-c, --continue` (host only): resume the agent's most recent session at the destination worktree path (combine with `-p`/`-P`; conflicts with `--fork`)
- `--no-hooks, --no-file-ops, --no-pane-cmds`: skip setup steps
- `--headless` (host only): create the worktree without a tmux target
- `--remote [name]` (host only): create the agent on a configured remote
- `--local` (host only): create the agent locally when the config places
  agents on a remote

#### Forks and Lima

`--fork` copies the transcript into the `~/.claude` directory of the host. When
workmux starts the new agent in a Lima VM, the agent reads the `~/.claude`
directory of the VM, so it does not find the copy. Before you run or hand over
`add --fork` on the macOS or Linux path, print the sandbox keys of the global
workmux config:

```bash
yq '.sandbox | {"enabled": .enabled, "backend": .backend}' "$(workmux config path)"
```

The project `.workmux.yaml` or `.workmux.yml` can set the same keys, and its
values win. When `enabled` is `true` and `backend` is `lima`, do not pass
`--fork`. Tell the user that the new agent cannot resume this conversation.
Then dispatch without `--fork`, and summarize the conversation in the prompt.

### List worktrees

```bash
workmux list          # worktrees in the current repo
workmux list --all    # worktrees across every repo with a tracked agent
workmux list --pr     # with GitHub PR status
workmux list <name>   # filter by handle or branch
```

Shows branch, agent status, tmux window status, and unmerged commits.

### Merge a branch

```bash
workmux merge                 # merge current branch into main
workmux merge <branch>        # merge specific branch
workmux merge --rebase        # rebase before merging (linear history)
workmux merge --squash        # squash all commits into one
workmux merge --into <branch> # merge into a different target branch
workmux merge --keep          # merge but keep worktree/window/branch
workmux merge --notification  # show system notification on success
```

Merges the branch, deletes the tmux window, removes the worktree, and
deletes the local branch. Use the `/merge` skill for the full workflow
(commit, rebase, then merge).

### Remove worktrees

```bash
workmux remove                # current worktree
workmux remove <name>...      # specific worktrees
workmux rm --gone             # worktrees whose remote branch was deleted
workmux rm --all              # all worktrees
workmux rm -f <name>          # force, skip confirmation
workmux rm --keep-branch      # keep the branch, remove worktree + window
```

### Open / close windows

```bash
workmux open <name>           # open or switch to tmux window
workmux open --new            # force a new window (creates suffix -2, -3)
workmux open <name> -p "..."  # open with a prompt for agent panes
workmux open <name> --continue  # reopen and resume the agent's last session
workmux close <name>          # close tmux window, keep worktree
```

### Interact with other agents

These commands target agents by their worktree handle. If the handle is
not found in the current repo, workmux searches all active agents globally.
Use `project:handle` syntax to disambiguate when names collide.

```bash
# Check agent statuses
workmux status                          # agents in the current repo
workmux status --all                    # agents across every tracked repo
workmux status auth api-tests           # specific agents

# Wait for agents
workmux wait agent-a agent-b            # block until done
workmux wait agent-a --timeout 3600     # with timeout (seconds)
workmux wait agent-a agent-b --any      # wait for first to finish
workmux wait agent-a --status working   # wait for specific status

# Read agent terminal output
workmux capture agent-a                 # last 200 lines (default)
workmux capture agent-a -n 50           # last 50 lines

# Send instructions to an agent
workmux send agent-a "fix the tests"    # short message
workmux send agent-a "/merge"           # send a skill command
workmux send agent-a -f followup.md     # from file
workmux send myproject:docs "update the API section"  # cross-project

# Run shell commands in an agent's worktree
workmux run agent-a -- pytest tests/    # wait and stream output
workmux run agent-a -b -- npm run build # run in background
```

### Other commands

```bash
workmux path <name>           # print worktree filesystem path
workmux dashboard             # TUI dashboard of all active agents
workmux config edit           # open global config in $EDITOR
workmux config reference      # print default config with all options documented
workmux init                  # generate .workmux.yaml in current project
```

## Configuration

Two levels: global (`~/.config/workmux/config.yaml`) and project
(`.workmux.yaml`). Project overrides global.

### Key options

```yaml
agent: claude                    # default agent for <agent> placeholder
merge_strategy: rebase           # merge, rebase, or squash
mode: window                     # window or session

panes:
  - command: <agent>             # <agent> resolves to configured agent
    focus: true
  - split: horizontal            # second pane with shell

files:
  copy:
    - .env                       # copy from main worktree
  symlink:
    - node_modules               # symlink from main worktree

post_create:
  - '<global>'                   # include global hooks
  - npm install                  # project-specific setup

base_branch: develop             # default base for new worktrees
window_prefix: wm-               # tmux window name prefix
```

Use `'<global>'` in project config arrays to include global values.

For the full configuration reference with all options documented, run
`workmux config reference`.

### Agent detection

Built-in agents (`claude`, `gemini`, `agy`, `codex`, `opencode`, `kiro-cli`,
`vibe`, `pi`, `omp`, `grok`) are auto-detected in pane commands and receive
prompt injection automatically. The `<agent>` placeholder resolves to the
configured agent.

## Common Workflows

### Finishing work: direct merge

Use `/merge` to commit, rebase onto the base branch, and merge in one
step. This cleans up the worktree, tmux window, and branch.

### Finishing work: PR-based

1. Commit changes
2. `git push -u origin HEAD`
3. Use `/open-pr` to write a PR description and open in browser
4. After PR is merged remotely, clean up with `workmux rm --gone`

### Delegating tasks

Use `/worktree` to spin off tasks into parallel worktree agents. The
agent writes a prompt file, then runs `workmux add -b -P <file>` or hands it
to the user.

For full lifecycle orchestration (spawn, monitor, merge), use
`/coordinator`. It does not run in a VM guest.

### Cross-project worktree creation

`workmux add` creates a worktree in the current working repository. Set the
command's working directory to the target project and pass `--parent-session`
to place the managed window directly in a specific tmux session. The working
directory and tmux session are independent. Background and agent tool
invocations can omit `$TMUX_PANE`, so coordinated dispatch should always pass
`--parent-session` when placement matters. Workmux creates the parent session
when it does not exist, so do not bootstrap it with `tmux new-window` or
`tmux new-session`.

```bash
(cd <project-path> && workmux add <branch> -b -P <prompt-file> --parent-session <session>)
```

On the macOS path, hand this command to the user. A VM guest cannot run it,
because a guest starts agents only in the repository of its own pane and
rejects `--parent-session`. So a guest also hands it over, to type in a host
terminal.

Use `--target-name <name>` only when the managed tmux target needs a name that
differs from the worktree-derived default. Run `workmux` commands from the
target repository so it creates the worktree from the correct Git repository
and base branch.

Do NOT research before dispatching. Use context you already have, but
do not explore or read code just to write the prompt. Worktree agents
can read files from other projects via absolute paths, so reference
other projects by path and let the agent explore on its own.

## Related Skills

- **`/merge`**: commit, rebase, and merge the current branch
- **`/rebase`**: rebase with smart conflict resolution
- **`/worktree`**: delegate tasks to parallel worktree agents
- **`/coordinator`**: orchestrate multiple agents (spawn, monitor, merge)
- **`/open-pr`**: write PR description and open in browser
