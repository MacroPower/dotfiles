// Claude-audit loads the transcripts of Claude Code into a SQLite
// database. SQL queries can then find denials, errors, slow calls,
// large results, slow turns, and slow hooks across every saved session.
//
// It reads each .jsonl file under ~/.claude/projects, which holds the
// main transcripts and the nested transcripts of subagents. The
// --projects flag names another directory. It writes to
// $XDG_STATE_HOME/claude-audit/audit.db, and the --db flag names
// another file.
//
// The database records how far each transcript was read. A later run
// reads only the lines that Claude Code added after that point, and it
// fills in the result of each call that an earlier run read without a
// result. The rows of a transcript remain in the database after Claude
// Code deletes the file.
//
// Each batch of rows commits together with the read positions that it
// covers. A run therefore holds the write lock only for one batch at a
// time, and a run that stops early continues at the last batch.
//
// These queries show what the tables answer:
//
//	-- The calls of the last week that something denied.
//	SELECT started_at, tool, denial_kind, error FROM tool_calls
//	WHERE denial_kind IS NOT NULL AND started_at > date('now', '-7 days');
//
//	-- The tools with the most calls that took more than 10 seconds.
//	SELECT tool, count(*), max(seconds) FROM tool_calls
//	WHERE seconds > 10 GROUP BY tool ORDER BY 2 DESC;
//
//	-- The hook commands that took the most time in total.
//	SELECT event, command, sum(duration_ms) FROM hooks
//	GROUP BY event, command ORDER BY 3 DESC LIMIT 10;
//
//	-- The tools whose results put the most text into the context.
//	SELECT tool, count(*), sum(result_chars) FROM tool_calls
//	GROUP BY tool ORDER BY 3 DESC LIMIT 10;
//
// The column result_chars counts the characters of the text of a result,
// because a transcript does not record the tokens of each result.
//
// The seconds of a call include the time that the call waited for an
// approval.
//
// The database holds prompts and tool inputs, which can contain
// secrets, so only its owner can read it.
package main
