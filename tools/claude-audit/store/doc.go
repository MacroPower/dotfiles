// Package store writes transcript records to a SQLite database.
//
// The table tool_calls holds one row for each tool call. The tables
// prompts, turns, and hooks hold the prompts that the user typed, the
// duration of each turn, and the duration of each hook run. The table
// files holds how far each transcript was read.
//
// Every write is safe to repeat. A record that the database already
// holds does not add a row, so a caller can read a transcript again from
// its start. Claude Code copies lines of a conversation into the
// transcript of each fork of it. Such a copy does not add a row either,
// and the row keeps the values of the copy that came first.
//
// The columns seconds, is_error, and result_chars of a tool call are NULL
// until a batch brings the result of the call. The columns error and
// denial_kind, and the permission columns, are also NULL when the result
// does not hold their value.
//
// [Open] adds result_chars to a database that lacks the column, and
// clears its read positions. The next run then reads every transcript
// again and fills in the column. It remains NULL for a call whose
// transcript Claude Code deleted before that run.
package store
