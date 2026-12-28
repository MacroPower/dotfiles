// Hook-router is a Claude Code hook handler that inspects tool invocations
// and manages plan-mode lifecycle state.
//
// It handles these hook events:
//
//   - PreToolUse:Bash evaluates command deny and ask rules from
//     --command-rules JSON. A rule can exempt a git call that names a
//     remote whose URL is a local path. The hook reads that URL with
//     git from the repository of the call. It denies a foreground
//     `sleep` over the --sleep-guard-config ceiling and a foreground
//     `tail -f` piped to `grep -m`. It never checks a
//     run_in_background call for either. With --rm-guard, it denies
//     an rm or rmdir whose target Claude Code stops on a permission
//     prompt. With --pkill-guard, it denies a `pkill -f` whose
//     pattern matches the shell that runs the command. It lints the
//     commit message or pull request text a `git commit` or `gh pr
//     create` carries through --message-lint-config and denies with the
//     findings. It rewrites read-only grep and find into rg and bfs,
//     and rewrites kubectl with KUBECONFIG.
//     When the DOTFILES_CLAUDE_UNSANDBOXED environment variable is
//     not empty, it ignores --auto-allow. It then asks before each
//     command that its deny checks pass, except a plain monitoring
//     call of wm-coordinator, such as `workmux status`.
//   - PreToolUse:MCP evaluates MCP tool allow, ask, and deny lists from
//     --mcp-rules JSON. "MCP" is a routing sentinel, and the tool name
//     comes from the payload. A conditional rule in the same JSON
//     allows a call of its tool when the arguments meet every
//     condition. Every other call of that tool gets an ask. A
//     condition on a branch name reads the current branch of the
//     repository that the call names when the call names no branch. A
//     condition on a pull request holds when the state database
//     records that an agent opened it. It lints the tool arguments
//     that the toolFields of --message-lint-config name, and findings
//     deny the call before the allow or ask decision. A deny-listed
//     tool skips the lint.
//   - PreToolUse:FileWrite asks, under --write-guard, before a Write,
//     Edit, MultiEdit, or NotebookEdit call in plan or
//     bypassPermissions mode writes a path that the sandbox denies to
//     commands. "FileWrite" is a routing sentinel like "MCP".
//   - PreToolUse:ExitPlanMode gates plan exit behind plan-reviewer. When
//     it allows the call, it records the plan path and the baseline
//     commit. The session counts as in plan mode until the user accepts
//     the plan or leaves plan mode by hand. The call of a teammate
//     passes without a review or a record, because the lead gets that
//     plan.
//   - PreToolUse:EnterPlanMode resets plan session state.
//   - PermissionRequest answers the prompt of an unattended agent's tool
//     call with a deny, under --prompt-guard.
//   - PostToolUse:AskUserQuestion clears the session when the
//     question's option labels identify it as the Stop-gate question,
//     so the Stop gate releases for the plan cycle.
//   - PostToolUse:ExitPlanMode reports that the user accepted the plan
//     and kept the context, so it arms the post-impl question of Stop.
//     It also drops the pending plan handoff of the window, because the
//     session that wrote the plan continued. It ignores the event of a
//     teammate.
//     StopFailure and Interrupt drop it as well when they come from the
//     main conversation.
//   - PostToolUse:Bash runs the matching file formatter on each file
//     the command changed (tool_response.bashEditDiff.changedFiles,
//     present when Claude Code's bashEditDiffEnabled setting is on).
//     Then it compacts redundant successful output (ANSI strip and run
//     collapse) through updatedToolOutput. When archiving is on, it
//     writes the uncompacted stream to a file and appends a pointer, so
//     the dropped detail remains recoverable.
//   - PostToolUse:CreatePullRequest records the pull request that a
//     create_pull_request call of the GitHub MCP server opened, so a
//     conditional rule can allow later edits to it. "CreatePullRequest"
//     is a routing sentinel like "MCP", and the hook matcher names the
//     tool.
//   - PostToolUse:JobLogs removes the escape sequences and the timestamp
//     of each line from the job logs that a get_job_logs call of the
//     GitHub MCP server returned. It replaces the result through
//     updatedToolOutput and archives the original log, the way
//     PostToolUse:Bash does. "JobLogs" is a routing sentinel like
//     "CreatePullRequest". Claude Code saves a result that exceeds its
//     limit for MCP output to a file before the hook runs, and the
//     router does not change that file.
//   - PostToolUse:ToolCall records the run time of each call that
//     succeeded in the database of --events-db. "ToolCall" is a routing
//     sentinel like "MCP", and the tool name comes from the payload.
//   - PostToolUse:Write/Edit/MultiEdit runs the matching file formatter
//     on the written file, then the matching linter from --linter-rules.
//     Findings block through exit code 2, which reaches the agent that
//     made the edit. A Write reports every finding, and an Edit reports
//     those on the lines it wrote and those it created elsewhere in the
//     file.
//   - PostToolUseFailure records the run time of each call that failed in
//     the database of --events-db. For a Bash command, it also records
//     the command, the exit code, and the output in the state database.
//   - Stop blocks in plan mode with a message that tells Claude to
//     continue the plan. After the user accepts a plan, it blocks with a
//     message that instructs an AskUserQuestion call, until the
//     post-impl question has an answer for the current plan cycle. It
//     blocks with the same message when the user leaves plan mode by
//     hand after an allowed ExitPlanMode call. It also drops the pending
//     plan handoff.
//   - TeammateIdle applies that same post-impl gate to an in-process
//     teammate, once per teammate, through exit code 2.
//   - SubagentStart records the spawned agent's type and id.
//   - PreCompact records the compaction trigger on the session.
//   - SessionStart migrates a pending plan handoff onto the new
//     session, which starts when the user accepts a plan and clears the
//     context. It also sweeps orphaned kubectx dirs and expired archives.
//   - SessionEnd removes the session's kubectx dir.
//   - UserPromptSubmit clears plan-guard state when the prompt invokes
//     a wrap-up skill from --commit-skills. A prompt outside plan mode
//     takes the session out of plan mode, because no event reports that
//     the user leaves plan mode by hand.
//
// An event with no case here is a no-op; the router never guesses a
// handler for one it does not recognize.
//
// With --agent-scope, the router handles only the payloads from the
// main conversation or only those from a subagent, and ignores the
// rest. Two hook entries on one event can then each serve one caller.
//
// With --prompt-guard, the router denies each call of an unattended agent
// that needs a permission prompt. No one answers the prompts of an
// unattended agent, so a prompt holds the agent until someone stops its
// run. A PreToolUse handler denies the agent's call where it asks for
// any other caller, and the deny carries the reason of the ask. The
// PermissionRequest handler denies the other prompts that Claude Code
// fires that event for. Claude Code skips the event for a prompt that
// only a person can answer, so such a prompt still holds the agent.
//
// Session state is persisted in a SQLite database. Its bash_failures
// table keeps each failed Bash command for 30 days. This query lists
// them:
//
//	SELECT created_at, session_id, cwd, exit_code, command, output
//	FROM bash_failures ORDER BY id DESC;
//
// Claude Code reads some nonzero exit codes as a result and not as a
// failure, such as the exit code 1 of a grep without a match. Such a
// command is not in the table. A command that ends in the background is
// not in the table either, because its call returned before the command
// failed. By default, Claude Code also moves a command that reaches its
// timeout to the background.
//
// With --events-db, the router also writes to a second SQLite
// database. A row that belongs to a tool call names the call and the
// agent that made it. No row holds the arguments of a call. When a write
// fails or another process holds the lock for too long, the router logs
// the failure and drops the row.
//
// Each deny, ask, and allow that the router returns on a tool call gets
// a row in the decisions table, which also names the rule that decided
// the call. The router returns its decision before it writes the row.
// PostToolUse findings and the blocks of Stop and TeammateIdle do not
// get a row.
//
// This query counts the denies and asks of each rule:
//
//	SELECT rule, pattern, action, count(*) FROM decisions
//	WHERE action != 'allow' GROUP BY 1, 2, 3 ORDER BY 4 DESC;
//
// Each finished tool call that fires PostToolUse or PostToolUseFailure
// gets a row in the tool_calls table. Its duration_ms is the run time
// that Claude Code reports, which excludes permission prompts and
// PreToolUse hooks. For a command or an agent that runs in the
// background, it covers only the time until the call returned. Claude
// Code does not fire either event for a call that it rejects before the
// tool starts or for a call that the user cancels.
//
// This query lists the calls that ran for more than 10 seconds:
//
//	SELECT created_at, session_id, tool_use_id, tool, duration_ms, result
//	FROM tool_calls WHERE duration_ms > 10000 ORDER BY duration_ms DESC;
//
// Each run of the router gets a row in the runs table, whether or not
// the run decided a call. The row holds these values:
//
//   - event and route are the values of --event and --tool. Claude Code
//     starts one run for each hook entry that an event matches, and
//     route tells apart the entries that pass different --tool values.
//     The runs with the route ToolCall and the runs of
//     PostToolUseFailure do not hold up the agent, because
//     home/claude.nix makes their entries async.
//   - tool, session_id, agent_id, and tool_use_id come from the payload.
//     Each one is empty when the payload leaves it out.
//   - decision_id is the id of the row that the run wrote to the
//     decisions table. It is NULL when the run wrote none.
//   - wall_us is the wall time in microseconds since --start-us. The
//     wrapper in home/claude.nix sets that flag to the time at which it
//     starts the router. Without the flag, wall_us leaves out the start
//     of the process.
//   - user_us and system_us are the CPU time of the router in
//     microseconds. They include the CPU time of the wrapper shell, so
//     they can add up to more than wall_us.
//   - peak_rss_bytes is the peak resident memory of the router in bytes.
//   - children_user_us, children_system_us, and children_peak_rss_bytes
//     are the same values for the programs that the router ran, such as
//     git, the formatters, and the linters. The peak is the one of the
//     largest program. On Linux, a program that needs less memory than
//     the router shows about the peak of the router. The values are 0
//     when the router did not run a program.
//
// The values leave out the write of the row itself. A run that Claude
// Code kills, such as at the timeout of its hook, does not get a row.
//
// A Write, Edit, or MultiEdit gets two PostToolUse rows with an empty
// route, one for each --agent-scope entry in home/claude.nix. The run
// whose scope does not match the caller does nothing, and no column
// names the scope. The entry for the main conversation runs in the
// background (asyncRewake), so its runs do not hold up the agent.
//
// This query lists the event, route, tool, and rule of the runs that
// took the most time:
//
//	SELECT r.event, r.route, r.tool, d.rule, count(*) AS runs,
//	  sum(r.wall_us) / 1000 AS wall_ms,
//	  sum(r.user_us + r.system_us) / 1000 AS cpu_ms,
//	  sum(r.children_user_us + r.children_system_us) / 1000 AS children_cpu_ms,
//	  max(r.peak_rss_bytes) >> 20 AS peak_mib
//	FROM runs r LEFT JOIN decisions d ON d.id = r.decision_id
//	GROUP BY 1, 2, 3, 4 ORDER BY wall_ms DESC;
//
// A run whose wall time is much longer than its own CPU time and the
// CPU time of its programs waited, such as for a database lock or for a
// busy CPU.
//
// With --log-file, the router appends its log to that file, one JSON
// record per line. When the file reaches --log-max-bytes, the router
// renames it to the same path with ".1" appended and starts an empty
// file. It keeps --log-backups renamed files, numbered from the most
// recent, and removes the files past that count.
//
// With --check-flags, the router parses the flags that configure its
// handlers and handles no event. It exits with an error that names the
// first flag whose value does not parse, such as an --mcp-rules
// pattern that does not compile. It opens neither the log file nor a
// database. The wrapper build in home/claude.nix runs this check,
// because the same value otherwise fails every hook event. Claude Code
// treats that failure as a hook error that does not block, so each
// tool call then runs without the guards of the router.
//
// The binary is thin wiring: event dispatch, flag parsing, and the
// handlers that connect Claude Code's hook protocol to the underlying
// engines. The engines themselves live in independent, importable
// subpackages:
//
//   - hook: protocol I/O.
//   - cmdrules: command deny and ask rules.
//   - mcprules: MCP tool allow, ask, and deny resolution, by tool name
//     and by the arguments of a call.
//   - formatter: file-formatter routing.
//   - linter: file-linter routing and finding filtering.
//   - compact: output compaction.
//   - archive: uncompacted-output archiving.
//   - searchrewrite: rewriting grep into rg and find into bfs.
//   - sleepguard: the guard for foreground waits, such as a long sleep.
//   - rmguard: the unresolvable rm target guard.
//   - pkillguard: the guard for a `pkill -f` that ends its own shell.
//   - writeguard: the sandbox write boundary for file tools.
//   - promptguard: the tool calls whose prompt no one answers.
//   - msglint: commit message, pull request, and MCP tool argument
//     linting.
//   - state: SQLite session state.
//   - events: the SQLite record of decisions, tool calls, and runs.
//   - usage: the CPU time and the peak memory of the process.
//   - logrotate: rotation of the log file by size.
//   - kubectx: kubectl gating and session dir lifecycle.
//   - git: repo queries.
//   - postimpl: the post-implementation skill catalog.
//
// The one import between subpackages is msglint's use of
// linter for findings and mcprules for tool patterns. Only this package
// composes them.
//
// The gittest subpackage serves the tests, and no engine imports it.
// It keeps the git config, the template directory, the global ignore
// file, the global attributes file, and the repository of the
// developer from the tests. It keeps the system attributes file of the
// machine from the tests as well. It also makes git init create each
// repository in the default formats of git, whatever formats the
// environment of the developer selects. Each test package that runs
// git imports it.
package main
