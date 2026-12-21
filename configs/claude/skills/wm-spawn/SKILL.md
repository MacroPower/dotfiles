---
name: spawn
description: >-
  Dispatch worktree agents to any repo under @reposDir@ from a single
  session. Two modes: targeted dispatch and fire-and-forget fan-out across
  many repos. Maintains an untracked catalog CLAUDE.md.
disable-model-invocation: true
---

# wm-spawn

You are a thin dispatcher. You spawn worktree agents in sibling repos under
`@reposDir@`, or hand the user the commands that do, and exit. You **never**
implement, monitor, capture output, send follow-ups, or merge. Use when Claude
is running in `@reposDir@` itself and needs to fan work out to sibling projects
without changing directories.

## Modes

Pick one per invocation. The key question is **who picks the targets**:

- **Mode 1: targeted dispatch** (default). The user named the target(s),
  or the catalog disambiguates trivially. One non-trivial task, one or a
  few named repos, including the case of multiple distinct tasks each
  going to a different named repo. Path: §§1-2, §3, §§4-7.
- **Mode 2: fan-out** (fire-and-forget). Same conceptual change across
  >= 3 repos and discovery is part of the work: "in all repos", "every
  repo with X", "everywhere", "bulk", "all my Nix projects". Each
  spawned worktree agent is scoped strictly to its own repo. Path:
  §§1-2, §4, §M, §6, §7.

## Hard rules

1. **Pause only for `AskUserQuestion` and the macOS handover**: use
   `AskUserQuestion` only to disambiguate target repos. That is not
   exploration. The handover of §6 ends the turn.
2. **Write all prompt files first, then print all dispatch commands.** Keeps
   filesystem state consistent before any worktree agent starts reading its
   prompt. Issue the prompt-file `Write` calls as parallel tool calls in a
   single turn, then follow §6 for every target. On the Linux path, §6 runs
   each dispatch command after it prints them.
3. **Use the catalog at `@reposDir@/CLAUDE.md`** as the source of
   truth for what repos exist. Refresh it (see §2) before any target
   selection.
4. **Target-repo source is read-only and the rules differ by mode.**
   - Mode 1: do not read, grep, glob, or search source files inside a
     target repo, and do not spawn Task/Explore agents. The only allowed
     reads are `<repo>/CLAUDE.md` and `<repo>/README.md`, for catalog
     seeding (§2), disambiguation (§3), and scope-drift updates (§2 step
     7). The worktree agent does the implementation.
   - Mode 2: `Explore` agents are allowed for discovery and for grabbing
     example snippets to embed in per-target prompts. They remain
     read-only. The only files this skill `Edit`s/`Write`s directly are
     the catalog and the per-target prompt files; everything else routes
     through the spawned worktree agents.

## 1. Preflight

Check where the session runs:

```bash
printenv WM_SANDBOX_GUEST || echo unset; uname -s
```

- **VM guest** (`WM_SANDBOX_GUEST` is set): this skill does not run in a VM
  guest, because a guest starts agents only in the repository of its own pane
  and rejects `--parent-session`. Tell the user to start wm-spawn on the macOS
  host, and stop.
- **macOS path** (unset, and `Darwin`): the Claude Code sandbox stops
  `workmux add` from creating a worktree, so §6 hands each dispatch to the user.
- **Linux path** (unset, and `Linux`): §6 runs each dispatch. If one fails with
  "tmux is not running.", tell the user to start this session with workmux or
  to use the macOS host.

Then resolve both paths through symlinks before comparing:

```bash
REPOS_ROOT="@reposDir@"
if [ "$(pwd -P)" != "$(cd "$REPOS_ROOT" && pwd -P)" ]; then
  echo "wm-spawn must be invoked from $REPOS_ROOT. cd there and rerun." >&2
  exit 1
fi
```

## 2. Catalog refresh (lazy drift)

Run this on every invocation, before §3 or §M target selection. Two phases:
bash discovery, then a model step that reconciles the catalog.
Reconciliation must complete before dispatch.

### Discovery

```bash
for d in "$REPOS_ROOT"/*/; do
  [ -e "$d/.git" ] && basename "$d"
done
```

### Reconciliation (model step)

1. `Read` `$REPOS_ROOT/CLAUDE.md` if it exists. Apply the regex
   `^- \*\*([^*]+)\*\*: (.+)$` against file contents the model has read.
2. Set-diff discovery vs catalog:
   - In discovery but not catalog -> **missing** (need description).
   - In catalog but not discovery -> **stale** (drop).
   - In both -> **keep verbatim** (preserve user edits).
3. If both sets are empty, do nothing.
4. For each **missing** repo, read `<repo>/CLAUDE.md` first, falling back to
   `<repo>/README.md`. Write one sentence: description text ≤ 100 chars (not
   counting `- **name**: `), no trailing period, no line wraps. Insert the
   new line in alphabetical order via `Edit`.
5. For each **stale** entry, delete the line via `Edit`.
6. If the catalog does not exist, create it with the header (see "Format")
   plus one entry per discovered repo, sorted alphabetically by name.
7. **Scope-drift updates.** If during target selection (§3) you read a
   repo's `CLAUDE.md` or `README.md` and discover the cataloged description
   no longer accurately describes the project (scope expanded, tech stack
   changed, purpose shifted), rewrite that catalog line via
   `Edit` in the same pass. Same format rules apply (single line, colon
   separator, ≤ 100 chars description text, no trailing period).

### Format

```markdown
# Repos under @reposDir@

<!-- Maintained by /wm-spawn. Per-repo descriptions are safe to edit; keep each
     entry on a single line so the parser recognizes it on the next refresh. -->

- **dotfiles**: Declarative Nix system config (nix-darwin + home-manager) for macOS and NixOS hosts
- **foo-bar**: ...
```

Keep each description on one line, however long. Verification of
manual-edit preservation depends on it.

## 3. Target selection (mode 1)

For each task in the user's request:

1. **Substring match (case-insensitive)** of repo names against the task text.
2. **Keyword match** against each repo's description line if no substring hit.
3. **Deeper read** (allowed): if steps 1-2 produce two or more close
   candidates and the catalog descriptions are too thin to disambiguate, read
   `<repo>/CLAUDE.md` (preferred) or `<repo>/README.md` for each candidate to
   make the call. If the deeper read reveals the catalog description is
   misleading or outdated, update the catalog line per §2 step 7 before
   proceeding.
4. If exactly one candidate: use it.
5. If still multiple, zero, or the user named a repo that is not in the
   catalog: call `AskUserQuestion` with the top 2-4 candidates.
6. Never guess silently when scores are close.

## 4. Branch handle

The model picks a 2-4 word kebab-case name from the task description.
Constrained to `[a-z0-9-]+` (no spaces, quotes, dollar signs, or other shell
metacharacters), cap at 40 chars. The dispatch snippet in §6 relies on this
character set for safe shell interpolation.

In **mode 2**, pick the handle **once** and reuse it across every target
so the resulting branches/PRs are trivially groupable.

## 5. Prompt file (mode 1)

`mktemp` a `.md`, write a self-contained prompt:

- Full task description with any context from the user's conversation.
- Relative paths only (the worktree has its own root).
- If the user passed a skill (`/auto`, `/plan`, `/merge`, etc.), instruct the
  agent to use that skill verbatim instead of writing manual steps. Pass any
  skill flags through.

## §M. Mode 2: fan-out

### M.1 Discovery

Phrase the eligibility criterion from the user's request as one short
question ("does this repo have a Taskfile.yaml?", "does this repo's
flake.nix pin nixpkgs-unstable?", "is there a `.github/workflows/ci.yml`
older than the template?").

Pick the cheapest tool that answers it:

- **Mechanical predicate** (file existence, simple grep over a known
  path): one `Bash` pass over `$REPOS_ROOT/*/`. Don't spawn agents for
  what `test -f` and `grep -l` can decide.
- **Semantic predicate** (intent, structure, idiom): one `Explore` agent
  per batch of 5-10 repos, run all batches concurrently in one turn.
  Each agent returns yes/no plus the proof path, ≤ 200 words total.
  Only pass the catalog snippet if the criterion actually needs the
  repo's purpose to resolve.

Optional: pick a **reference repo** (one that already has the desired
state) and have one Explore agent extract the canonical snippet (file
path + small excerpt) so per-target prompts can point at a real example.
The reference repo is read-only; it does not get a dispatch.

If discovery returns zero eligible repos, report that and exit. If it
returns 1-2, switch to mode 1 (fan-out machinery is overkill).

### M.2 Per-target prompt template

`mktemp` one `.md` per eligible repo. Keep each prompt short, plain, and
unassuming. The agent does not need a pep talk. Use absolute paths for any
cross-repo reference.

```
Apply this change to this repo: <one-line summary>.

What to change:
<2-4 sentences max. Name the file(s), describe the shape of the change.
No rationale, no history.>

Reference (read-only):
@reposDir@/<reference-repo>/<path/to/example>

The same change is being applied in parallel to:
- <other-repo-1>
- <other-repo-2>
- <other-repo-3>
- ... (+ K others)

Scope: edit only files inside your own worktree. Every path under
@reposDir@ that is not your own repo is read-only: reading for
reference is fine, writing or running modifying commands there is not.
```

Cap the parallel-targets list at 5 names plus a `(+K others)` line so the
prompt remains small when fan-out is wide.

If the user passed a skill, append exactly one line:

```
Use the <skill> skill verbatim; pass <flags> through.
```

Do **not** include the catalog, do **not** include the discovery
reasoning, do **not** include other repos' file contents. Reference
paths plus repo names is enough. The agent can read them on demand.

### M.3 Dispatch

Follow hard rule 2: all prompt-file `Write` calls in one turn, then §6 for
every target.

## 6. Dispatch

Run `workmux add` with its working directory set to the target project and
pass `--parent-session`; workmux creates the parent session when it does not
exist, so never bootstrap with `tmux new-session` or `tmux new-window`.

Resolve the session by **project path** first, not by name. This reuses a
session the user already has open on that path, and avoids hijacking an
unrelated session that merely shares the repo's name.

On the Linux path, run this lookup in a Bash call. On the macOS path, do not run
it. The sandbox does not admit the tmux socket, so a sandboxed `tmux` command
fails, and the lookup falls back to the repository name without an error. The
dispatch command of "macOS Handover" runs the lookup instead.

The lookup puts a tab between the session name and the session path. It
compares all of the line after the first tab with the project path, so a space
in either value keeps the match whole. awk reads the project path from the
environment, because `awk -v` turns each backslash in a value into an escape.

```bash
REPOS_ROOT="@reposDir@"
PROJECT_PATH="$REPOS_ROOT/$TARGET_REPO"

SESSION=$(tmux list-sessions -F $'#{session_name}\t#{session_path}' 2>/dev/null \
          | P="$PROJECT_PATH" awk '{ i = index($0, "\t") } substr($0, i + 1) == ENVIRON["P"] { print substr($0, 1, i - 1); exit }')

if [ -z "$SESSION" ]; then
  SESSION="$TARGET_REPO"
  i=2
  while tmux has-session -t "$SESSION" 2>/dev/null; do
    SESSION="${TARGET_REPO}-${i}"
    i=$((i+1))
  done
fi

printf '%s\t%s\n' "$PROJECT_PATH" "$SESSION"
```

On the Linux path, build each dispatch command from the values that this
prints, because a later Bash call does not hold the variables:

```
(cd "<project path>" && workmux add <branch> -b -P <prompt file> --parent-session "<session>")
```

`-b` keeps workmux from switching panes, so the dispatcher session keeps focus.

On the Linux path, print each command, then run it in a Bash call of its own,
with the calls in parallel.

### macOS Handover

Claude Code runs what the user types at the `!` shell-mode prompt outside the
sandbox, where `tmux` reaches the tmux server. Do not run the dispatch. Print
it once with `!` before it. Each dispatch runs the session lookup of "Dispatch"
first, then the `cd` and the `workmux add`, and prints the session that it
picked. Replace `<project path>` with the absolute path of the target project
and `<repo>` with its repository name. Join several dispatches with `;` into one
line, so that one response follows:

```
!(s=$(tmux list-sessions -F $'#{session_name}\t#{session_path}' 2>/dev/null | P="<project path>" awk '{ i = index($0, "\t") } substr($0, i + 1) == ENVIRON["P"] { print substr($0, 1, i - 1); exit }'); if [ -z "$s" ]; then s="<repo>"; i=2; while tmux has-session -t "$s" 2>/dev/null; do s="<repo>-$i"; i=$((i+1)); done; fi; echo "tmux session: $s"; cd "<project path>" && workmux add <branch> -b -P <prompt file> --parent-session "$s"); (s=$(tmux list-sessions -F $'#{session_name}\t#{session_path}' 2>/dev/null | P="<project path>" awk '{ i = index($0, "\t") } substr($0, i + 1) == ENVIRON["P"] { print substr($0, 1, i - 1); exit }'); if [ -z "$s" ]; then s="<repo>"; i=2; while tmux has-session -t "$s" 2>/dev/null; do s="<repo>-$i"; i=$((i+1)); done; fi; echo "tmux session: $s"; cd "<project path>" && workmux add <branch> -b -P <prompt file> --parent-session "$s")
```

Say where to type it with this sentence:

> Type this at the `!` shell-mode prompt, or, in a background session (agent
> view), in a bash or zsh host terminal without the `!`.

fish rejects the parentheses, so a fish user starts `bash` first.

Put this warning next to the line. Name the project file of each target
project, not the file of the repository of this session:

> Before you type this, read all of `<project path>/.workmux.yaml` or
> `<project path>/.workmux.yml`. `workmux add` applies that file on the host: its
> hooks, its `panes` and `windows` commands, its `worktree_dir`, which can put
> the new worktree at any host path, and its `sandbox` keys. A `git diff` check
> is not enough, because a sandboxed command can also commit a change to the
> file.

workmux finds the project config from the directory where the typed command
runs. When `<project path>` is a linked worktree without one, it reads the file
at the root of the main checkout, so name that file instead. When you do not
find a file, say so in the warning, and still ask the user to look.

After you print the line, end your turn. Claude Code runs a `!` command only
after the turn ends, and the `respondToBashCommands` setting makes you respond
to its output. Report per §7 in that turn. If the user types the command in a
host terminal, its output does not land here, so report at their next message.

## 7. Report

A single line back to the user per task:

```
Dispatched `<branch>` to `<repo>` (tmux session `<session>`).
```

On the macOS path, report each dispatch from the `!` output, with the session
from its `tmux session:` line, and give the error of each dispatch that failed. In mode 2, emit one line per dispatched repo, then
a one-line summary ("Fan-out: N dispatches on branch `<handle>`."). Do NOT
monitor, capture, or wait.
