# History mode

Find the friction that recurs across past sessions, and file each problem
that the Claude Code config or a project still causes. `history.py` reads
the database of past sessions and the event database of hook-router, and
its `--help` describes each command. In the commands of this file, replace
`<script>` with the path of `history.py` that `SKILL.md` gives.

## Load

Run `claude-audit` in a Bash call with `run_in_background: true`, and wait
for its completion notification. It adds the new lines of each transcript
to the database. The first load on a host reads every saved transcript, so
it can run longer than the timeout of a foreground Bash call. A run that
stops early keeps its progress, so run it again to continue.

## Collect

Run each of these commands on the period that the user named:

```sh
python3 <script> groups --since 30d
python3 <script> corrections --since 30d
python3 <script> slow --since 30d
python3 <script> large --since 30d
```

`--since` takes hours, days, or weeks, such as `12h`, `30d`, or `2w`.
Convert any other period, such as three months to `90d`. When the user did
not name a period, leave `--since` out, and the script covers the last 30
days.

- `groups` lists the errors and the denials that share a message. The
  group that most sessions hold comes first, because one session can
  repeat a call many times. The `rules` line of a group names the
  hook-router rules behind its denials, such as `command-deny (gh api)`.
  When a denial has no rule, Claude Code itself denied the call, or
  hook-router did not record the rule with the ID of the call. The
  `projects` line counts the sessions of the group in each project. It names
  a project by the path of its directory, with a hyphen in place of each
  character such as `/`, and counts a worktree as its main checkout.
- `corrections` lists the prompts around each call that the user rejected
  or interrupted. The prompt after the call, or the text that the user
  typed into the dialog, can hold a correction.
- `slow` lists the calls that took a minute or longer. A time in the list
  `Exact run times` does not include the wait for an approval. A time that
  starts with `at most` is an upper bound, because it includes that wait.
- `large` lists the calls whose result put about 5000 tokens or more into
  the context, and totals them for each tool. The token counts are
  estimates. To see more calls of one tool, pass `--tool <name>`. A call
  with the mark `subagent` filled only the context of that subagent, so it
  matters less than a call of the main conversation.

Do not query the database for raw error counts. Many nonzero exits of Bash
are normal, such as a search without a match.

## Select

Work through the groups from the top, and keep a group only when a change
to the Claude Code config or to the repository of a project can prevent its
calls. Pick the project that holds the fix, as the Friction section of the
`track-issue` skill says. The `projects` line is evidence for that choice:

- A group in several unrelated projects usually needs a fix in `dotfiles`.
- A group in one project can need a fix in that project, such as a line in
  its CLAUDE.md or a change to its Taskfile. It can also come from a global
  rule or skill that only the work of that project uses, so read the message
  before you choose.

Then apply these rules:

- Keep a denial that recurs although its rule is right. The model then
  learns of the rule only from the denial, so the guidance needs a change.
- Drop an error that belongs to normal work, such as a 404 on a guessed
  URL or a compile error during an edit.
- Join groups that have the same cause.

Keep a correction only when it is about how Claude worked and at least two
sessions hold it. Drop a change of mind about the product.

Keep a slow call only when a change to the Claude Code config or to the
repository of its project can shorten it. Calls with the same cause must
also have run in at least two sessions. Drop a call that is slow because of
its work, such as a subagent or a large build.

Keep a large call only when a change can shrink its result without a loss of
what the session needed. Calls with the same cause must also have run in at
least two sessions. Examples are a command that needs a quieter flag, a
skill that sends Claude to a whole file for one section, and an MCP tool
that returns fields that nobody reads. Drop a result that the work needed
in full.

## Existing fixes

Drop each problem that its repository already fixes. In the main
conversation, do so before you read any excerpt. The directory that the
`DOTFILES_REPOS_DIR` variable names holds the `dotfiles` repository and the
repositories of the other projects. When the repository of a problem is not
on this host, continue without this check and say so in the task.

1. Search the repository that holds the fix for the rule, the hook message,
   the skill, or the tool that the group names. For a rule with a pattern,
   search for the command or the tool of the pattern.
2. Find the commits that changed it during the period, with
   `git log -S '<text>'` or `git log -- <file>`.
3. Compare the date of a commit that fixes the problem with the `last` date
   of the group. Drop the group when no call follows the fix. Sessions
   load a fix in `dotfiles` only after the next `task switch` on their host,
   so calls soon after the commit can still come from the old config. A
   session in a worktree loads a fix in its project only after its branch
   holds the commit.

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
transcript file itself, because one file can fill the context. For the same
reason, only the agents of a workflow read a transcript with the
`transcript` command. When the excerpt shows normal work, drop the problem.
For a large call, check whether the next steps used most of the result or
only a small part of it.

An upper bound alone does not show that a call was slow. Drop such a call
when its excerpt does not show a sign of a long run, such as a timeout.

## File

Handle each remaining problem on its own:

1. Search the project that holds the fix for an existing aven task, as the
   Duplicates section of the `track-issue` skill says. When an open task
   matches, add the evidence of this period as a note instead of filing.
2. File the problem through the `track-issue` skill when no open or
   canceled task matches. When a canceled task matches, do not file the
   problem again, and name the ref of that task as a link in the report.

Give the evidence in the task: the normalized message, the rule, the count
of sessions and calls, the projects, the period, and one or two tool use
IDs. For a slow call, give its time, and say whether the time is an upper
bound. For a large call, give its estimated tokens, and name the part that
the session used. Quote only the part of an excerpt that shows the problem,
and redact secrets.

Then report as the Report section of `SKILL.md` says. Also name each top
group that you dropped because a commit already fixes it, with that
commit.
