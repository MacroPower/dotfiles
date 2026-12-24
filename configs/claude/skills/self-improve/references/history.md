# History mode

Find the friction that recurs across past sessions, and file each problem
that the config still causes. `history.py` reads the database of past
sessions, and its `--help` describes each command. In the commands of this
file, replace `<script>` with the path of `history.py` that `SKILL.md`
gives.

## Load

Run `claude-audit` in a Bash call with `run_in_background: true`, and wait
for its completion notification. It adds the new lines of each transcript
to the database. The first load on a host reads every saved transcript, so
it can run longer than the timeout of a foreground Bash call. A run that
stops early keeps its progress, so run it again to continue.

## Collect

Run both commands on the period that the user named:

```sh
python3 <script> groups --since 30d
python3 <script> corrections --since 30d
```

`--since` takes hours, days, or weeks, such as `12h`, `30d`, or `2w`.
Convert any other period, such as three months to `90d`. When the user did
not name a period, leave `--since` out, and the script covers the last 30
days.

- `groups` lists the errors and the denials that share a message. The
  group that most sessions hold comes first, because one session can
  repeat a call many times.
- `corrections` lists the prompts around each call that the user rejected
  or interrupted. The prompt after the call, or the text that the user
  typed into the dialog, can hold a correction.

Do not query the database for raw error counts. Many nonzero exits of Bash
are normal, such as a search without a match.

## Select

Work through the groups from the top, and keep a group only when a change
to the config can prevent its calls. The config covers skills, agents,
hooks, permission rules, MCP servers, and CLAUDE.md.

- Keep a denial that recurs although its rule is right. The model then
  learns of the rule only from the denial, so the guidance needs a change.
- Drop an error that belongs to normal work, such as a 404 on a guessed
  URL or a compile error during an edit.
- Join groups that have the same cause.

Keep a correction only when it is about how Claude worked and at least two
sessions hold it. Drop a change of mind about the product.

## Current config

Drop each problem that the config already fixes, before you read any
transcript. The config lives in the `dotfiles` repository, in the directory
that the `DOTFILES_REPOS_DIR` variable names.

1. Search the repository for the rule, the hook message, the skill, or the
   tool that the group names.
2. Find the commits that changed it during the period, with
   `git log -S '<text>'` or `git log -- <file>`.
3. Compare the date of a commit that fixes the problem with the `last` date
   of the group. Drop the group when no call follows the fix. Sessions
   load a fix only after the next `task switch` on their host, so calls
   soon after the commit can still come from the old config.

A group can hold calls from before and after a partial fix. Run `groups`
again with a period that starts after the fix to see what remains.

## Excerpts

Read excerpts only for the problems that remain, and for at most the five
that recur in the most sessions. For each one, read one or two of the calls
that the group lists:

```sh
python3 <script> excerpt <tool_use_id>
```

An excerpt shows what Claude tried before the call and what it did next.
Use it to find the cause that the message does not name. Do not open the
transcript file itself, because one file can fill the context. When the
excerpt shows normal work, drop the problem.

## File

Handle each remaining problem on its own:

1. Search the `dotfiles` project for an existing aven task, as the
   Duplicates section of the `track-issue` skill says. When an open task
   matches, add the evidence of this period as a note instead of filing.
2. File the problem through the `track-issue` skill when no open or
   canceled task matches. When a canceled task matches, do not file the
   problem again, and name the ref of that task in the report.

Give the evidence in the task: the normalized message, the count of
sessions and calls, the period, and one or two tool use IDs. Quote only the
part of an excerpt that shows the problem, and redact secrets.

Then report as the Report section of `SKILL.md` says. Also name each top
group that you dropped because the config already fixes it, with the
commit.
