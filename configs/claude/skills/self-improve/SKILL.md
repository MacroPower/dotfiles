---
name: self-improve
description: >-
  Retrospective on the current session's friction (broken tool calls,
  repeated prompts, slow calls, context bloat, wasted effort). With
  --since, or when the user asks about past sessions, find the friction
  that recurs across them. --effort sets how thorough the review is.
argument-hint: "[--effort low|medium|high|xhigh|max] [--since <period>]"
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
  `This session`.

`--effort <level>` sets how thorough the review is, for this session and for
past sessions. Without it, the level is `medium`. When the value is not one
of the levels in this list, name the levels to the user and stop.

- **`low`:** a quick pass. For this session, skip the Measurements section.
  For past sessions, follow `history.md`, but run only the `groups` command
  of its Collect section, and skip its Excerpts section.
- **`medium`:** follow the section `This session` or `history.md` in full,
  without a workflow.
- **`high`, `xhigh`, and `max`:** read
  `${CLAUDE_SKILL_DIR}/references/workflow.md` and follow it instead. It
  runs the review as a workflow of at most 4, 9, and 20 agents. In its text,
  `<skill>` is `${CLAUDE_SKILL_DIR}`, and `<session id>` is
  `${CLAUDE_SESSION_ID}`. A workflow can use millions of tokens, so use these
  levels only when the user names one.

Any other argument names the friction to review first.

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
- A long-running tool call that a change can shorten or move to the
  background. Examples are a check that repeats finished work, a full test
  suite run for one test, and a foreground wait.
- A tool call that bloated the context, such as a whole file read for one
  section, an unfiltered log, or an MCP response of which you needed one
  field. Bloat triggers earlier compaction, which loses detail.
- A user correction of how you worked.

In the main conversation, work from what is in context, and read the raw
transcript only when the user points you at one. The agents of a workflow read
transcripts through `history.py`.

### Measurements

The context does not show how long a call ran or how many tokens its result
took, so measure both. Run `claude-audit` in a Bash call with
`run_in_background: true`. The first load on a host reads every saved
transcript, so review the other kinds of friction until it completes. Then
run:

```sh
python3 ${CLAUDE_SKILL_DIR}/scripts/history.py slow --session ${CLAUDE_SESSION_ID}
python3 ${CLAUDE_SKILL_DIR}/scripts/history.py large --session ${CLAUDE_SESSION_ID}
```

- `slow` lists the calls that took a minute or longer. A time that starts
  with `at most` includes the wait for an approval.
- `large` lists the calls whose result took about 5000 tokens or more. The
  token counts are estimates.

Judge each call by whether its work needed the time or the tokens. Drop a
large build, a subagent, or a file that you had to read in full. Keep a call
when a change to a skill, a CLAUDE.md, a script, or a tool can shorten it or
its output in later sessions. Also look for small calls that repeat, such as
several reads of one file, because the lists show only single calls.

## Report

End by telling the user which tasks you filed or added notes to, grouped by
project, with each ref and title. Write each ref as a link, such as
`[APP-7KQ9](aven://APP-7KQ9)`. Also describe each problem that you did not
file because aven does not track its project. If you did not find systemic
friction, say that you filed nothing.
