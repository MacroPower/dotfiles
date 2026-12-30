---
name: track-issue
description: >-
  Load when you notice a bug or issue outside the current task, when the user
  defers one, when the user asks to file or defers a feature or another
  change, or when you hit a notable issue with Claude Code or its config, to
  file it as an aven task.
---

# Track Issue

File an issue that falls outside the current task as an aven task, then
return to the task. The task keeps the issue on record, so the session can
remain narrow.

Track defects, failing tests, wrong docs, and issues that the user defers.
Also track features, refactors, and other changes that the user asks you to
file or defers. Skip issues that the current task fixes, and skip style
preferences. Record what you already saw, and do not investigate further or
design the change.

## Project

File the issue in the current project, which the `Project:` line of the
session-start aven context names. The Friction section picks the project of
an issue that slowed or misled Claude.

Pass `--project <key>` to `aven add`, `aven search`, and `aven list`.
Without the flag, each command uses the project that aven infers from the
working directory. That project is not always the one that you file in.
When the directory belongs to no project, `aven add` fails, and
`aven search` and `aven list` return the tasks of every project.

Do not pass `--project` to `aven note` or `aven related add`. The ref
already selects the task, and both commands reject the flag. `aven edit`
reads the flag as a request to move the task to that project, so leave it
off there too.

## Friction

Friction is an issue that slowed or misled Claude, such as a denied tool
call, a wrong instruction, or a missing doc. File it in the project whose
repository holds the fix, and add `--label self-improve` in every project:

- **`dotfiles`:** the fix changes what Claude Code loads in every project.
  The `dotfiles` repository holds the global CLAUDE.md, and the skills,
  agents, hooks, permission rules, and MCP servers of the user.
- **The project of the session:** the fix changes a file of its repository.
  Examples are its CLAUDE.md, the skills and settings in its `.claude/`
  directory, its Taskfile, its scripts, its tests, and its docs.

When a change in either repository can fix the friction, ask whether a
session in an unrelated project can hit it. If so, file it in `dotfiles`.
Otherwise, file it in the project of the session, so that the global config
does not hold the facts of one project. When the fix needs a change in both
repositories, file one task in each project, and link the two with
`aven related add <ref> <other-ref>`.

`aven project list` lists the projects that aven tracks. When it does not
list the project that holds the fix, do not file the friction in another
project, and do not create the project. Describe the friction in your report
instead.

## Scope

File one task for each commit or pull request that the fix takes. When
the issue holds several changes that land apart, such as two unrelated
defects, file an epic with one child task for each change. When you cannot
tell how many commits the fix takes, file one task, and name the possible
split in its description.

## Duplicates

Search first with `aven search --limit 10 --project <key> "<terms>"`. The
command prints the best matches first. Raise the limit only when a close
match is at the end of the list.

If an open task matches, add the new evidence with `aven note <ref>`
instead of filing. If a done task matches, file a new task and link the two
with `aven related add <new-ref> <old-ref>`. If a canceled task matches, do
not refile, and mention its ref.

## Filing

Pick the template by the type of the task, as the Title section says.
Every `fix` task takes the defect template, and every task of another type
takes the change template.

The defect template records what failed:

```sh
aven add --project <key> "<title>" --label fix --description-stdin <<'EOF'
<a summary of one to four lines: the symptom and where it shows>

## Observed
<what happened, how often, and where: a file and line, a command, or a page>

## Expected
<what should happen>

## Reproduction
<the minimal steps or context>

## Evidence
<verbatim errors, output, code, or the user's words, with secrets redacted>
EOF
```

The change template records what the change adds and why:

```sh
aven add --project <key> "<title>" --label <type> --description-stdin <<'EOF'
<a summary of one to four lines: the change and what it enables>

## Goal
<the capability or the change, and what it lets the user or the system do>

## Current state
<what happens now: the gap, the workaround, or the manual step>

## Motivation
<why the change matters, with the user's words when the user asked for it>

## References
<files and lines, docs, links, and related tasks that the work starts from>

## Open questions
<the choices that the user or the implementer must make first>
EOF
```

Open each description with the summary, as plain lines before the first
heading, so a reader learns the task without reading the sections. Leave
out the Open questions section when no choice is open. Fill every other
section of both templates, so the task stands alone after the session
ends.

## Title

Title the task in plain sentence case, by its type:

- **`fix`:** name the symptom, not the fix, as in
  `Retry loop ignores the context deadline`.
- **Every other type:** name the change, and open with a verb, as in
  `Add a per-request timeout to the HTTP client`.

The title does not take a Conventional Commits type or scope. The commit
or the pull request that closes the task takes a title of its own.

Give the task one label that names the Conventional Commits type of the
change that closes it. Pick the type from `feat`, `fix`, `docs`,
`refactor`, `perf`, `test`, `build`, `ci`, and `chore`: `fix` for a
defect, and `feat` for a missing capability. The label holds the type
alone, never a scope. Pass it to `aven add` with `--label <type>`, next to
any other label such as `self-improve`. When `aven add` fails with
`unknown-label`, create the label with `aven label create <type>`, then
file the task again.

Leave the status and priority at their defaults for the user to triage.

## Epic

Every task belongs to one epic. Pick the epic in this order:

1. An open epic of the work that the issue belongs to, such as the epic
   of the feature in which you found it.
   `aven list --epics --open --project <key>` lists the open epics.
2. A new epic, when the issue holds several changes, as the Scope section
   says. File the epic with
   `aven add --project <key> "<title>" --epic`, then file each child.
3. The `Miscellaneous` epic of the project, for a standalone task.
   `aven list --epics --project <key>` lists every epic, whatever its
   status. When the project has no `Miscellaneous` epic, file it with
   `aven add --project <key> "Miscellaneous" --epic`. When it is done or
   canceled, reopen it with `aven edit <ref> --status inbox`.

Title a new epic as you title a task. Name the symptom when the epic
collects the fixes of one defect, and name the change otherwise. Leave the
type label off, because each child carries its own. The `Miscellaneous`
epic keeps that exact title, so that every agent finds the same epic.

After you file the task, add it to the epic with
`aven epic add <ref> <epic-ref>`.

## Report

Give each ref and title on one line in your final message, with the ref
of its epic. Write each ref as a link, such as
`[APP-7KQ9](aven://APP-7KQ9)`. In a fork, that line is the whole final report.
