---
name: track-issue
description: >-
  Load when you notice a bug or issue outside the current task, when the user
  defers one, or when you hit a notable issue with Claude Code or its config,
  to file it as an aven task.
---

# Track Issue

File an issue that falls outside the current task as an aven task, then
return to the task. The task keeps the issue on record, so the session can
stay narrow.

Track defects, failing tests, wrong docs, and issues that the user defers.
Skip issues that the current task fixes, and skip style preferences. Record
what you already saw, and do not investigate further or design a fix.

## Project

File the issue in the current project, which the `Project:` line of the
session-start aven context names. File friction with Claude Code or its
config in the `dotfiles` project with `--label self-improve`. The config
covers skills, agents, hooks, permission rules, MCP servers, and CLAUDE.md.

Pass `--project <key>` to `aven add`, `aven search`, and `aven list`.
Without the flag, each command uses the project that aven infers from the
working directory. That project is not always the one that you file in.
When the directory belongs to no project, `aven add` fails, and
`aven search` and `aven list` return the tasks of every project.

Do not pass `--project` to `aven note` or `aven related add`. The ref
already selects the task, and both commands reject the flag. `aven edit`
reads the flag as a request to move the task to that project, so leave it
off there too.

## Scope

File one task for each commit or pull request that the fix takes. When
the issue holds several changes that land apart, such as two unrelated
defects, file an epic with one child task for each change. When you cannot
tell how many commits the fix takes, file one task, and name the possible
split in its description.

## Duplicates

Search first with `aven search --project <key> "<terms>"`. If an open task
matches, add the new evidence with `aven note <ref>` instead of filing. If a
done task matches, file a new task and link the two with
`aven related add <new-ref> <old-ref>`. If a canceled task matches, do not
refile, and mention its ref.

## Filing

```sh
aven add --project <key> "<title>" --description-stdin <<'EOF'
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

Title the task as a Conventional Commits subject in lowercase,
`<type>(<scope>): <summary>`, as in
`fix(mcp-git): retry loop ignores the context deadline`. Pick the type
from `feat`, `fix`, `docs`, `refactor`, `perf`, `test`, `build`, `ci`, and
`chore`: `fix` for a defect, and `feat` for a missing capability. The
scope names the tool or the domain that the change touches. The summary
names the symptom or the goal, not the fix. The commit or the pull request
that closes the task takes a title of its own.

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

Title a new epic as you title a task. The `Miscellaneous` epic keeps that
exact title, so that every agent finds the same epic.

After you file the task, add it to the epic with
`aven epic add <ref> <epic-ref>`.

## Report

Give each ref and title on one line in your final message, with the ref
of its epic. In a fork, that line is the whole final report.
