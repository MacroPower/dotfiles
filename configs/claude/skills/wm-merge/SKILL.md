---
name: merge
description: Commit, rebase, and merge the current branch.
disable-model-invocation: true
allowed-tools: Read, Bash, Glob, Grep
---

<!-- Customize the commit style and rebase behavior to match your workflow. -->

<!-- Local deviation from upstream: workmux-store-meta-outside-config.patch
moves branch.<n>.workmux-base from .git/config into
$GIT_COMMON_DIR/workmux-config, so the base-branch lookup below reads that
file instead of upstream's plain `git config`. -->

<!-- Local deviation from upstream: show_diff.py of the commit skill prints the
git diff below in place of upstream's plain `git diff HEAD`, because it limits
the size of the diff. -->

**Arguments:** `$ARGUMENTS`

Check the arguments for flags:

- `--keep`, `-k`: pass `--keep` to `workmux merge` (keeps the worktree and tmux window after merging)
- `--no-verify`, `-n`: skip the pre-merge hooks (see Step 3)

Strip all flags from arguments.

Commit, rebase, and merge the current branch.

This command finishes work on the current branch by:

1. Committing all uncommitted changes
2. Rebasing onto the base branch
3. Running `workmux merge`, or handing it to the user, to merge and clean up

## Step 1: Commit

Check for staged, unstaged, and untracked changes with `git status --porcelain`. If there are changes, stage all of them with `git add -A`, review the staged diff, and create a single git commit with an appropriate message. Skip this step if the working tree is clean.

The commit subject must be 70 characters or less. The description must wrap at 70 characters. Use plain ASCII characters only. Keep the description short and to the point.

### Context

- Current git status: !`git status`
- Current git diff (staged and unstaged changes): !`${CLAUDE_SKILL_DIR}/../commit/scripts/show_diff.py HEAD`
- Current branch: !`git branch --show-current`
- Recent commits: !`git log --oneline -10`

### Conventional Commit Reference

If the codebase follows conventional commits (visible in recent commits above), the commit type must follow these rules:

- build: changes that affect the build system or external dependencies
- ci: changes to our CI configuration files and scripts
- docs: documentation only changes
- feat: a new feature
- fix: a bug fix
- perf: a code change that improves performance
- refactor: a code change that neither fixes a bug nor adds a feature
- style: changes that do not affect the meaning of the code (e.g. white-space, formatting)
- test: adding missing tests or correcting existing tests
- chore: changes that affect auxiliary tools (e.g. linter version/configs)

## Step 2: Rebase

Get the base branch from git config:

```
git config --file "$(git rev-parse --git-common-dir)/workmux-config" --get "branch.$(git branch --show-current).workmux-base"
```

If no base branch is configured, default to "main".

If the base branch does not exist locally (`git rev-parse --verify --quiet
<base-branch>` prints nothing), skip this step. A workspace on a remote server
does not hold that branch, and `workmux merge --rebase` rebases on the local
machine instead.

Rebase onto the local base branch (do NOT fetch from origin first):

```
git rebase <base-branch>
```

Use the local branch name, such as `main` and not `origin/main`.

If conflicts occur:

- BEFORE resolving any conflict, understand what changes were made to each
  conflicting file in the base branch
- For each conflicting file, run `git log -p -n 3 <base-branch> -- <file>` to
  see recent changes to that file in the base branch
- The goal is to preserve BOTH the changes from the base branch AND our branch's
  changes
- After resolving each conflict, stage the file and continue with
  `git rebase --continue`
- If a conflict is too complex or unclear, ask for guidance before proceeding

## Step 3: Merge

Check where the session runs:

```bash
printenv WM_SANDBOX_GUEST || echo unset; uname -s
```

Take the matching path. Include `--keep` only if the `--keep` flag was passed in
arguments.

- **VM path** (`WM_SANDBOX_GUEST` is set): workmux started this session in a
  sandbox VM. Run `workmux merge --rebase --notification [--keep]`. It reaches
  the host over the workmux RPC. The host skips every hook, so the
  `--no-verify` argument changes nothing.
- **macOS path** (unset, and `Darwin`): the Claude Code sandbox stops
  `workmux merge` from removing the worktree, so hand the command to the user
  (see "macOS Handover").
- **Linux path** (unset, and `Linux`): run
  `workmux merge --rebase --notification [--keep] [--no-verify]`, with
  `--no-verify` only if that flag was passed in arguments. If it fails with
  "tmux is not running.", tell the user to start this session with workmux or
  to use the macOS host.

The merge puts the branch into the base branch and cleans up the worktree and
tmux window (unless `--keep` is used).

### macOS Handover

Get the root of the task worktree with `git rev-parse --show-toplevel`. Print
this line once, with that path in it, quoted when it holds a space:

```
!(cd <worktree root> && workmux merge --rebase --notification --no-hooks [--keep])
```

Say where to type it with this sentence:

> Type this at the `!` shell-mode prompt, or, in a background session (agent
> view), in a bash or zsh host terminal without the `!`.

fish rejects the parentheses, so a fish user starts `bash` first.

`--no-hooks` keeps the hooks of the project's workmux config from running on the
host. It also skips the pre-merge hooks, so the command does not need the
`--no-verify` argument.

Then end your turn. Claude Code runs a `!` command only after the turn ends.
When its output lands, report the result of the merge.
