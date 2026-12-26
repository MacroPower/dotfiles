---
name: self-improve
description: >-
  Retrospective on the current session's friction (broken tool calls,
  repeated prompts, wasted effort). With --since, or when the user asks
  about past sessions, find the friction that recurs across them.
argument-hint: "[--since <period>]"
---

# Self-Improve

**Arguments:** $ARGUMENTS

Review sessions for friction, and file each systemic problem with the
`track-issue` skill. Systemic problems recur in later sessions until someone
changes the Claude Code config or the repository that causes them. Skip
one-off slips of your own. Two real tasks beat ten speculative ones.

The fix of a problem can belong to the `dotfiles` project, which holds the
Claude Code config of every session, or to the project that the session
worked in. Pick the project of each problem on its own, as the Friction
section of the `track-issue` skill says. One review can file tasks in both.

The arguments select the sessions to review:

- **Past sessions:** when the arguments hold `--since`, or when the user
  asks to review past sessions or the session history, read
  `${CLAUDE_SKILL_DIR}/references/history.md` and follow it. Its script
  is `${CLAUDE_SKILL_DIR}/scripts/history.py`. The default period is the
  last 30 days.
- **This session:** in every other case, follow the section
  `This session`. Other arguments name the friction to review first.

## This session

Each task points at something that happened this session.
Look for these kinds of friction:

- Tool calls that failed, or that a hook, a permission rule, or the fetch
  allowlist denied.
- A safe command that prompted for permission more than once.
- A CLAUDE.md line, skill, or agent that misled you or contradicted the
  user.
- A build, test, or lint command of the project that failed for a reason
  outside your change, or whose output hid the cause of a failure.
- A fact that you found by experiment because no doc stated it.
- Manual multi-step work that a skill, script, or Taskfile target can
  capture.
- Context bloat that guidance can prevent, such as a whole file read for
  one section or an unfiltered log. Bloat triggers earlier compaction, which
  loses detail.
- A user correction of how you worked.

Work from what is in context, and read the raw transcript only when the
user points you at one.

## Report

End by telling the user which tasks you filed or added notes to, grouped by
project, with each ref and title. Also describe each problem that you did not
file because aven does not track its project. If you did not find systemic
friction, say that you filed nothing.
